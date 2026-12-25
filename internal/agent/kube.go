package agent

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"

	"github.com/orbit-platform/orbit/internal/platform/naming"
)

type uuidT = uuidAlias

var (
	gvrNamespaces    = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "namespaces"}
	gvrQuotas        = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "resourcequotas"}
	gvrServiceAccts  = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "serviceaccounts"}
	gvrConfigMaps    = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "configmaps"}
	gvrSecrets       = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "secrets"}
	gvrServices      = schema.GroupVersionResource{Group: "", Version: "v1", Resource: "services"}
	gvrDeployments   = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	gvrIngresses     = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses"}
	gvrNetworkPolicy = schema.GroupVersionResource{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies"}
	dnsLabelRe       = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)
)

// Kube applies Orbit workloads with server-side apply and observes
// deployments, pods, metrics and logs. Only namespaces labelled as Orbit
// managed for the exact organization/environment are ever modified.
type Kube struct {
	dyn             dynamic.Interface
	core            kubernetes.Interface
	metrics         metricsclient.Interface
	logger          *slog.Logger
	fieldMgr        string
	quotaCPU        string
	quotaMem        string
	namespacePrefix string
}

// NewKube builds clients from ORBIT_KUBECONFIG, in-cluster config or default
// kubeconfig. All clients share one rate-limited rest.Config.
func NewKube(kubeconfig, namespacePrefix, quotaCPU, quotaMem string, logger *slog.Logger) (*Kube, error) {
	var (
		rc  *rest.Config
		err error
	)
	if kubeconfig != "" {
		rc, err = clientcmd.BuildConfigFromFlags("", kubeconfig)
	} else {
		rc, err = rest.InClusterConfig()
		if err != nil {
			loading := clientcmd.NewDefaultClientConfigLoadingRules()
			cc := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(loading, &clientcmd.ConfigOverrides{})
			rc, err = cc.ClientConfig()
		}
	}
	if err != nil {
		return nil, errors.New("no Kubernetes configuration found (set ORBIT_KUBECONFIG or run in-cluster)")
	}
	rc.QPS = 30
	rc.Burst = 60
	rc.UserAgent = "orbit-agent"
	dyn, err := dynamic.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("create dynamic client: %w", err)
	}
	core, err := kubernetes.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("create kubernetes client: %w", err)
	}
	mc, err := metricsclient.NewForConfig(rc)
	if err != nil {
		return nil, fmt.Errorf("create metrics client: %w", err)
	}
	if namespacePrefix == "" {
		namespacePrefix = "orbit"
	}
	if quotaCPU == "" {
		quotaCPU = "4"
	}
	if quotaMem == "" {
		quotaMem = "8Gi"
	}
	return &Kube{dyn: dyn, core: core, metrics: mc, logger: logger, fieldMgr: "orbit-agent", quotaCPU: quotaCPU, quotaMem: quotaMem, namespacePrefix: namespacePrefix}, nil
}

// Ready verifies API server reachability for the agent readiness probe.
func (k *Kube) Ready(ctx context.Context) error {
	_, err := k.core.Discovery().ServerVersion()
	return err
}

func (k *Kube) nsName(app ApplicationRef) string {
	return naming.Namespace(app.OrganizationID, app.EnvironmentID)
}

func workloadName(app ApplicationRef) string { return naming.ApplicationName(app.ApplicationID) }

func labelsFor(app ApplicationRef) map[string]any {
	l := naming.CommonLabels(app.OrganizationID, app.ProjectID, app.EnvironmentID, app.ApplicationID)
	out := map[string]any{}
	for k, v := range l {
		out[k] = v
	}
	return out
}
func strLabelsFor(app ApplicationRef) map[string]string {
	return naming.CommonLabels(app.OrganizationID, app.ProjectID, app.EnvironmentID, app.ApplicationID)
}

func (k *Kube) ensureNamespace(ctx context.Context, app ApplicationRef) (string, error) {
	ns := k.nsName(app)
	obj, err := k.dyn.Resource(gvrNamespaces).Get(ctx, ns, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return "", err
	}
	if obj != nil {
		l := obj.GetLabels()
		if l["orbit.dev/managed"] != "true" || l["orbit.dev/organization-id"] != app.OrganizationID.String() || l["orbit.dev/environment-id"] != app.EnvironmentID.String() {
			return "", &statusError{msg: "namespace " + ns + " exists but is not an Orbit-managed namespace for this environment"}
		}
		return ns, nil
	}
	nsObj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{
			"name": ns,
			"labels": map[string]any{
				"orbit.dev/managed":                          "true",
				"orbit.dev/organization-id":                  app.OrganizationID.String(),
				"orbit.dev/project-id":                       app.ProjectID.String(),
				"orbit.dev/environment-id":                   app.EnvironmentID.String(),
				"app.kubernetes.io/managed-by":               "orbit",
				"pod-security.kubernetes.io/enforce":         "restricted",
				"pod-security.kubernetes.io/enforce-version": "latest",
				"pod-security.kubernetes.io/audit":           "restricted",
				"pod-security.kubernetes.io/warn":            "restricted",
			},
		},
	}}
	if _, err := k.dyn.Resource(gvrNamespaces).Create(ctx, nsObj, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		return "", err
	}
	return ns, nil
}

func (k *Kube) apply(ctx context.Context, gvr schema.GroupVersionResource, namespace string, obj *unstructured.Unstructured) error {
	ri := k.dyn.Resource(gvr)
	var err error
	if namespace == "" {
		_, err = ri.Apply(ctx, obj.GetName(), obj, metav1.ApplyOptions{FieldManager: k.fieldMgr, Force: true})
	} else {
		_, err = ri.Namespace(namespace).Apply(ctx, obj.GetName(), obj, metav1.ApplyOptions{FieldManager: k.fieldMgr, Force: true})
	}
	return err
}

func (k *Kube) ensureQuota(ctx context.Context, app ApplicationRef, ns string) error {
	cpuReq, _ := resource.ParseQuantity(k.quotaCPU)
	memReq, _ := resource.ParseQuantity(k.quotaMem)
	cpuLim := cpuReq.DeepCopy()
	cpuLim.Mul(2)
	memLim := memReq.DeepCopy()
	memLim.Mul(2)
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ResourceQuota",
		"metadata": map[string]any{"name": "orbit-quota", "namespace": ns, "labels": labelsFor(app)},
		"spec": map[string]any{"hard": map[string]any{
			"requests.cpu": cpuReq.String(), "requests.memory": memReq.String(),
			"limits.cpu": cpuLim.String(), "limits.memory": memLim.String(),
			"pods": "50", "services.loadbalancers": "0", "persistentvolumeclaims": "0",
		}},
	}}
	return k.apply(ctx, gvrQuotas, ns, obj)
}

func stringMap(m map[string]string) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

// ApplyDeployment applies a complete immutable runtime revision with
// server-side apply. The same call is used for deploy and rollback.
func (k *Kube) ApplyDeployment(ctx context.Context, req ApplyRequest) (ApplyResponse, error) {
	if err := ValidateApplyRequest(req); err != nil {
		return ApplyResponse{}, &statusError{msg: err.Error()}
	}
	app, spec := req.App, req.Spec
	ingressHost, ingressClass := req.IngressHost, req.IngressClass
	if ingressClass == "" {
		ingressClass = "nginx"
	}
	if len(ingressHost) > 253 || !dnsLabelRe.MatchString(ingressHost) {
		return ApplyResponse{}, &statusError{msg: "ingress_host must be a valid DNS hostname"}
	}
	if err := validateResources(spec); err != nil {
		return ApplyResponse{}, &statusError{msg: err.Error()}
	}
	ns, err := k.ensureNamespace(ctx, app)
	if err != nil {
		return ApplyResponse{}, mapAPIError(err)
	}
	if err := k.ensureQuota(ctx, app, ns); err != nil {
		return ApplyResponse{}, mapAPIError(err)
	}
	workload := workloadName(app)
	labels := labelsFor(app)
	sa := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata":                     map[string]any{"name": workload, "namespace": ns, "labels": labels},
		"automountServiceAccountToken": false,
	}}
	cm := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap",
		"metadata": map[string]any{"name": workload + "-config", "namespace": ns, "labels": labels},
		"data":     stringMap(spec.Variables),
	}}
	secData := map[string]any{}
	for name, v := range spec.Secrets {
		secData[name] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	sec := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Secret", "type": "Opaque",
		"metadata": map[string]any{"name": workload + "-env", "namespace": ns, "labels": labels},
		"data":     secData,
	}}
	container := map[string]any{
		"name": "app", "image": spec.ImageRef + "@" + spec.ImageDigest, "imagePullPolicy": "IfNotPresent",
		"ports": []any{map[string]any{"name": "http", "containerPort": int64(spec.Port), "protocol": "TCP"}},
		"envFrom": []any{
			map[string]any{"configMapRef": map[string]any{"name": workload + "-config"}},
			map[string]any{"secretRef": map[string]any{"name": workload + "-env"}},
		},
		"resources": map[string]any{
			"requests": map[string]any{"cpu": spec.CPURequest, "memory": spec.MemoryRequest},
			"limits":   map[string]any{"cpu": spec.CPULimit, "memory": spec.MemoryLimit},
		},
		"securityContext": map[string]any{
			"runAsNonRoot": true, "allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}},
		},
		"readinessProbe": map[string]any{"httpGet": map[string]any{"path": spec.ReadinessPath, "port": int64(spec.Port)}, "periodSeconds": int64(5), "timeoutSeconds": int64(2), "failureThreshold": int64(3)},
		"livenessProbe":  map[string]any{"httpGet": map[string]any{"path": spec.LivenessPath, "port": int64(spec.Port)}, "periodSeconds": int64(10), "timeoutSeconds": int64(2), "failureThreshold": int64(3)},
	}
	if spec.StartupPath != "" {
		container["startupProbe"] = map[string]any{
			"httpGet":       map[string]any{"path": spec.StartupPath, "port": int64(spec.Port)},
			"periodSeconds": int64(spec.StartupPeriodSeconds), "failureThreshold": int64(spec.StartupFailureThreshold), "timeoutSeconds": int64(2),
		}
	}
	dep := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": workload, "namespace": ns, "labels": labels, "annotations": map[string]any{"orbit.dev/ingress-host": ingressHost}},
		"spec": map[string]any{
			"replicas": int64(spec.Replicas), "revisionHistoryLimit": int64(5),
			"strategy": map[string]any{"type": "RollingUpdate", "rollingUpdate": map[string]any{"maxSurge": "25%", "maxUnavailable": "25%"}},
			"selector": map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/name": workload, "app.kubernetes.io/instance": workload}},
			"template": map[string]any{
				"metadata": map[string]any{"labels": labels, "annotations": map[string]any{"orbit.dev/release-id": spec.ReleaseID}},
				"spec": map[string]any{
					"serviceAccountName": workload, "automountServiceAccountToken": false, "enableServiceLinks": false,
					"securityContext": map[string]any{"runAsNonRoot": true, "seccompProfile": map[string]any{"type": "RuntimeDefault"}},
					"containers":      []any{container},
				},
			},
		},
	}}
	svc := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": workload, "namespace": ns, "labels": labels},
		"spec": map[string]any{
			"type":     "ClusterIP",
			"selector": map[string]any{"app.kubernetes.io/name": workload, "app.kubernetes.io/instance": workload},
			"ports":    []any{map[string]any{"name": "http", "port": int64(spec.Port), "targetPort": int64(spec.Port), "protocol": "TCP"}},
		},
	}}
	ing := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "Ingress",
		"metadata": map[string]any{"name": workload, "namespace": ns, "labels": labels},
		"spec": map[string]any{
			"ingressClassName": ingressClass,
			"rules": []any{map[string]any{"host": ingressHost, "http": map[string]any{"paths": []any{map[string]any{
				"path": "/", "pathType": "Prefix",
				"backend": map[string]any{"service": map[string]any{"name": workload, "port": map[string]any{"number": int64(spec.Port)}}},
			}}}}},
		},
	}}
	netpol := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "networking.k8s.io/v1", "kind": "NetworkPolicy",
		"metadata": map[string]any{"name": workload, "namespace": ns, "labels": labels},
		"spec": map[string]any{
			"podSelector": map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/name": workload, "app.kubernetes.io/instance": workload}},
			"policyTypes": []any{"Ingress"},
			"ingress": []any{map[string]any{
				"from":  []any{map[string]any{"namespaceSelector": map[string]any{"matchLabels": map[string]any{"orbit.dev/ingress-allowed": "true"}}}},
				"ports": []any{map[string]any{"protocol": "TCP", "port": int64(spec.Port)}},
			}},
		},
	}}
	steps := []struct {
		gvr schema.GroupVersionResource
		obj *unstructured.Unstructured
	}{
		{gvrServiceAccts, sa}, {gvrConfigMaps, cm}, {gvrSecrets, sec}, {gvrDeployments, dep}, {gvrServices, svc}, {gvrIngresses, ing}, {gvrNetworkPolicy, netpol},
	}
	for _, st := range steps {
		if err := k.apply(ctx, st.gvr, ns, st.obj); err != nil {
			return ApplyResponse{}, mapAPIError(err)
		}
	}
	return ApplyResponse{Applied: true, Namespace: ns, WorkloadName: workload, IngressURL: "http://" + ingressHost, Message: "workload applied"}, nil
}

// RollbackDeployment re-applies the previous immutable runtime revision. The
// control plane resolves the exact prior image digest and env snapshot.
func (k *Kube) RollbackDeployment(ctx context.Context, req ApplyRequest) (ApplyResponse, error) {
	return k.ApplyDeployment(ctx, req)
}

func validateResources(s RuntimeSpec) error {
	for name, raw := range map[string]string{"cpu_request": s.CPURequest, "cpu_limit": s.CPULimit, "memory_request": s.MemoryRequest, "memory_limit": s.MemoryLimit} {
		if _, err := resource.ParseQuantity(raw); err != nil {
			return fmt.Errorf("%s is not a valid quantity", name)
		}
	}
	return nil
}

func (k *Kube) ScaleDeployment(ctx context.Context, app ApplicationRef, replicas int) error {
	if err := app.Validate(); err != nil {
		return &statusError{msg: err.Error()}
	}
	if replicas < 0 || replicas > 50 {
		return &statusError{msg: "replicas must be between 0 and 50"}
	}
	ns := k.nsName(app)
	workload := workloadName(app)
	cur, err := k.dyn.Resource(gvrDeployments).Namespace(ns).Get(ctx, workload, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return &statusError{msg: "not found: workload does not exist yet"}
	}
	if err != nil {
		return mapAPIError(err)
	}
	if cur.GetLabels()["orbit.dev/application-id"] != app.ApplicationID.String() {
		return &statusError{msg: "forbidden: workload ownership mismatch"}
	}
	patch := []byte(fmt.Sprintf(`{"spec":{"replicas":%d}}`, replicas))
	if _, err := k.dyn.Resource(gvrDeployments).Namespace(ns).Patch(ctx, workload, types.MergePatchType, patch, metav1.PatchOptions{FieldManager: k.fieldMgr}); err != nil {
		return mapAPIError(err)
	}
	return nil
}

func (k *Kube) DeleteApplication(ctx context.Context, app ApplicationRef) error {
	if err := app.Validate(); err != nil {
		return &statusError{msg: err.Error()}
	}
	ns := k.nsName(app)
	workload := workloadName(app)
	nsObj, err := k.dyn.Resource(gvrNamespaces).Get(ctx, ns, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return mapAPIError(err)
	}
	if nsObj.GetLabels()["orbit.dev/managed"] != "true" || nsObj.GetLabels()["orbit.dev/organization-id"] != app.OrganizationID.String() || nsObj.GetLabels()["orbit.dev/environment-id"] != app.EnvironmentID.String() {
		return &statusError{msg: "forbidden: namespace is not managed for this environment"}
	}
	targets := []struct {
		gvr  schema.GroupVersionResource
		name string
	}{
		{gvrDeployments, workload}, {gvrServices, workload}, {gvrIngresses, workload},
		{gvrConfigMaps, workload + "-config"}, {gvrSecrets, workload + "-env"}, {gvrNetworkPolicy, workload}, {gvrServiceAccts, workload},
	}
	for _, t := range targets {
		ri := k.dyn.Resource(t.gvr).Namespace(ns)
		cur, gerr := ri.Get(ctx, t.name, metav1.GetOptions{})
		if apierrors.IsNotFound(gerr) {
			continue
		}
		if gerr != nil {
			return mapAPIError(gerr)
		}
		if cur.GetLabels()["orbit.dev/application-id"] != app.ApplicationID.String() {
			continue // never delete another application's object
		}
		if derr := ri.Delete(ctx, t.name, metav1.DeleteOptions{PropagationPolicy: ptrDeletion()}); derr != nil && !apierrors.IsNotFound(derr) {
			return mapAPIError(derr)
		}
	}
	return nil
}

func ptrDeletion() *metav1.DeletionPropagation {
	p := metav1.DeletePropagationBackground
	return &p
}

// GetDeploymentStatus derives observed state exclusively from Kubernetes.
func (k *Kube) GetDeploymentStatus(ctx context.Context, app ApplicationRef) (DeploymentStatus, error) {
	if err := app.Validate(); err != nil {
		return DeploymentStatus{}, &statusError{msg: err.Error()}
	}
	ns := k.nsName(app)
	workload := workloadName(app)
	out := DeploymentStatus{Namespace: ns, WorkloadName: workload, ObservedAt: time.Now().UTC(), Pods: []PodStatus{}}
	dep, err := k.dyn.Resource(gvrDeployments).Namespace(ns).Get(ctx, workload, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		out.Message = "workload not found"
		out.ObservedState = mustJSON(map[string]any{"exists": false, "message": out.Message, "observed_at_unix": out.ObservedAt.Unix()})
		return out, nil
	}
	if err != nil {
		return DeploymentStatus{}, mapAPIError(err)
	}
	if dep.GetLabels()["orbit.dev/application-id"] != app.ApplicationID.String() {
		return DeploymentStatus{}, &statusError{msg: "forbidden: workload ownership mismatch"}
	}
	out.Exists = true
	gen, _, _ := unstructured.NestedInt64(dep.Object, "metadata", "generation")
	specReplicas, found, _ := unstructured.NestedInt64(dep.Object, "spec", "replicas")
	if !found {
		specReplicas = 1
	}
	observedGen, _, _ := unstructured.NestedInt64(dep.Object, "status", "observedGeneration")
	replicas, _, _ := unstructured.NestedInt64(dep.Object, "status", "replicas")
	updated, _, _ := unstructured.NestedInt64(dep.Object, "status", "updatedReplicas")
	ready, _, _ := unstructured.NestedInt64(dep.Object, "status", "readyReplicas")
	available, _, _ := unstructured.NestedInt64(dep.Object, "status", "availableReplicas")
	out.SpecReplicas, out.DesiredReplicas = int(specReplicas), int(specReplicas)
	out.ObservedReplicas, out.UpdatedReplicas, out.ReadyReplicas, out.AvailableReplicas = int(replicas), int(updated), int(ready), int(available)
	if host := dep.GetAnnotations()["orbit.dev/ingress-host"]; host != "" {
		out.IngressURL = "http://" + host
	}
	availableCond, progressingCond, failed := false, true, false
	if conds, ok, _ := unstructured.NestedSlice(dep.Object, "status", "conditions"); ok {
		for _, c := range conds {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			typ, _ := cm["type"].(string)
			st, _ := cm["status"].(string)
			reason, _ := cm["reason"].(string)
			msg, _ := cm["message"].(string)
			out.Conditions = append(out.Conditions, fmt.Sprintf("%s=%s:%s:%s", typ, st, reason, msg))
			switch typ {
			case "Available":
				availableCond = st == "True"
			case "Progressing":
				if reason == "ProgressDeadlineExceeded" || (st == "False" && reason != "NewReplicaSetAvailable") {
					failed, progressingCond = true, false
				}
			}
		}
	}
	out.Failed = failed
	genObserved := observedGen >= gen
	if out.DesiredReplicas == 0 {
		out.Ready = genObserved && availableCond && out.ReadyReplicas == 0 && out.UpdatedReplicas == 0
	} else {
		out.Ready = genObserved && availableCond && progressingCond && out.AvailableReplicas >= out.DesiredReplicas && out.UpdatedReplicas >= out.DesiredReplicas
	}
	switch {
	case failed:
		out.Message = "rollout failed: progress deadline exceeded"
	case out.Ready:
		out.Message = fmt.Sprintf("%d/%d replicas ready and available", out.AvailableReplicas, out.DesiredReplicas)
	case out.DesiredReplicas == 0:
		out.Message = "scaled to zero replicas"
	default:
		out.Message = fmt.Sprintf("%d/%d replicas available (%d updated)", out.AvailableReplicas, out.DesiredReplicas, out.UpdatedReplicas)
	}
	podRows, err := k.core.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + workload})
	if err == nil {
		usageByPod := map[string][2]int64{}
		metricsOK := true
		mList, mErr := k.metrics.MetricsV1beta1().PodMetricses(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + workload})
		if mErr != nil {
			metricsOK = false
			out.MetricsMessage = "metrics API (metrics-server) is unavailable"
		} else {
			for _, pm := range mList.Items {
				var cpu, mem int64
				for _, c := range pm.Containers {
					cpu += c.Usage.Cpu().MilliValue()
					mem += c.Usage.Memory().Value()
				}
				usageByPod[pm.Name] = [2]int64{cpu, mem}
			}
		}
		var totalCPU, totalMem int64
		for _, p := range podRows.Items {
			ps := PodStatus{Name: p.Name, Phase: string(p.Status.Phase)}
			for _, cs := range p.Status.ContainerStatuses {
				ps.Restarts += int(cs.RestartCount)
			}
			for _, cond := range p.Status.Conditions {
				if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
					ps.Ready = true
				}
			}
			if metricsOK {
				ps.MetricsAvailable = true
				if u, ok := usageByPod[p.Name]; ok {
					ps.CPUMillicores, ps.MemoryBytes = u[0], u[1]
				}
				totalCPU += ps.CPUMillicores
				totalMem += ps.MemoryBytes
			}
			out.Pods = append(out.Pods, ps)
		}
		if metricsOK {
			out.MetricsAvailable = true
			out.CPUMillicores, out.MemoryBytes = totalCPU, totalMem
		}
	} else if k.logger != nil {
		k.logger.Warn("listing pods for status failed", "namespace", ns, "error", err.Error())
	}
	out.ObservedState = mustJSON(map[string]any{
		"exists": out.Exists, "ready": out.Ready, "failed": out.Failed,
		"desired_replicas": out.DesiredReplicas, "spec_replicas": out.SpecReplicas, "observed_replicas": out.ObservedReplicas,
		"ready_replicas": out.ReadyReplicas, "available_replicas": out.AvailableReplicas, "updated_replicas": out.UpdatedReplicas,
		"message": out.Message, "ingress_url": out.IngressURL, "metrics_available": out.MetricsAvailable, "metrics_message": out.MetricsMessage,
		"cpu_millicores": out.CPUMillicores, "memory_bytes": out.MemoryBytes, "pods": out.Pods, "observed_at_unix": out.ObservedAt.Unix(),
	})
	return out, nil
}

// StreamLogs streams container logs for the application's pods. Follow with no
// pod name picks one ready pod and follows it until the caller cancels.
func (k *Kube) StreamLogs(ctx context.Context, req LogRequest, emit func(LogChunk) error) error {
	app := req.App
	if err := app.Validate(); err != nil {
		return &statusError{msg: err.Error()}
	}
	ns := k.nsName(app)
	workload := workloadName(app)
	tail := req.TailLines
	if tail < 1 || tail > 2000 {
		tail = 100
	}
	podRows, err := k.core.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + workload})
	if err != nil {
		return mapAPIError(err)
	}
	var targets []corev1.Pod
	if req.PodName != "" {
		if !strings.HasPrefix(req.PodName, workload+"-") || len(req.PodName) > 253 || !dnsLabelRe.MatchString(req.PodName) {
			return &statusError{msg: "pod_name does not belong to this application"}
		}
		for _, p := range podRows.Items {
			if p.Name == req.PodName {
				targets = append(targets, p)
			}
		}
		if len(targets) == 0 {
			return &statusError{msg: "not found: pod not found for this application"}
		}
	} else {
		for _, p := range podRows.Items {
			if p.Labels["orbit.dev/application-id"] == app.ApplicationID.String() {
				targets = append(targets, p)
			}
		}
		sort.SliceStable(targets, func(i, j int) bool {
			ri, rj := podReady(targets[i]), podReady(targets[j])
			if ri != rj {
				return ri
			}
			return targets[i].Name < targets[j].Name
		})
		if len(targets) > 10 {
			targets = targets[:10]
		}
		if req.Follow && len(targets) > 1 {
			targets = targets[:1]
		}
	}
	for _, p := range targets {
		if ctx.Err() != nil {
			return nil
		}
		tail64 := int64(tail)
		opts := &corev1.PodLogOptions{Container: "app", TailLines: &tail64, Timestamps: true, Follow: req.Follow}
		if req.SinceSeconds > 0 {
			since := int64(time.Now().Unix() - req.SinceSeconds)
			if since < 0 {
				since = 0
			}
			opts.SinceSeconds = &since
		}
		stream, err := k.core.CoreV1().Pods(ns).GetLogs(p.Name, opts).Stream(ctx)
		if err != nil {
			if k.logger != nil {
				k.logger.Debug("pod logs unavailable", "pod", p.Name, "error", err.Error())
			}
			continue
		}
		readAndEmit(ctx, p.Name, stream, emit)
		_ = stream.Close()
	}
	return nil
}

func podReady(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func readAndEmit(ctx context.Context, pod string, r io.Reader, emit func(LogChunk) error) {
	br := bufio.NewReaderSize(r, 16*1024)
	for sent := 0; sent < 5000; sent++ {
		if ctx.Err() != nil {
			return
		}
		line, err := br.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if len(line) > 32*1024 {
			line = line[:32*1024]
		}
		if line != "" {
			ts := int64(0)
			msg := line
			if sp := strings.IndexByte(line, ' '); sp > 0 {
				if parsed, perr := time.Parse(time.RFC3339Nano, line[:sp]); perr == nil {
					ts, msg = parsed.UnixNano(), line[sp+1:]
				}
			}
			if e := emit(LogChunk{PodName: pod, Message: msg, TimestampNanos: ts}); e != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func mustJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

type statusError struct{ msg string }

func (e *statusError) Error() string { return e.msg }

func mapAPIError(err error) error {
	if err == nil {
		return nil
	}
	var se *statusError
	if errors.As(err, &se) {
		return se
	}
	if apierrors.IsNotFound(err) {
		return &statusError{msg: "not found: resource does not exist"}
	}
	if apierrors.IsForbidden(err) {
		return &statusError{msg: "forbidden: kubernetes denied the operation"}
	}
	if apierrors.IsInvalid(err) || apierrors.IsBadRequest(err) {
		return &statusError{msg: "kubernetes rejected the resource specification"}
	}
	return fmt.Errorf("kubernetes operation failed: %w", err)
}

var _ = os.PathSeparator
