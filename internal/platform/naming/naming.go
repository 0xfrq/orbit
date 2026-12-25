// Package naming derives deterministic Kubernetes resource names and public
// hostnames from immutable Orbit IDs. Names never depend on user-editable
// display strings alone, so renames cannot orphan or collide resources.
package naming

import (
	"strings"

	"github.com/google/uuid"
)

func hexID(id uuid.UUID) string { return strings.ReplaceAll(id.String(), "-", "") }

// short returns the first n hex characters of a UUID (or all when shorter).
func short(id uuid.UUID, n int) string {
	h := hexID(id)
	if len(h) <= n {
		return h
	}
	return h[:n]
}

// Namespace returns the per-environment namespace holding workloads:
// orbit-<org8>-<env8>. Environment IDs are globally unique, so the namespace
// cannot collide across projects or tenants.
func Namespace(organizationID, environmentID uuid.UUID) string {
	return "orbit-" + short(organizationID, 8) + "-" + short(environmentID, 8)
}

// ApplicationName is the deterministic base name for an application's
// Deployment, Service, ConfigMap and Secret inside its environment namespace.
func ApplicationName(applicationID uuid.UUID) string {
	return "app-" + short(applicationID, 12)
}

// IngressHost builds a DNS-1123 hostname for the application: readable slugs
// (bounded) followed by an immutable application-ID suffix.
func IngressHost(baseDomain, appSlug, envSlug string, applicationID uuid.UUID) string {
	a := appSlug
	if len(a) > 20 {
		a = strings.TrimRight(a[:20], "-")
	}
	e := envSlug
	if len(e) > 14 {
		e = strings.TrimRight(e[:14], "-")
	}
	if a == "" {
		a = "app"
	}
	if e == "" {
		e = "env"
	}
	return a + "-" + e + "-" + short(applicationID, 8) + "." + strings.Trim(strings.ToLower(baseDomain), ".")
}

// CommonLabels are attached to every managed Kubernetes object for ownership
// probing and safe orphan cleanup.
func CommonLabels(organizationID, projectID, environmentID, applicationID uuid.UUID) map[string]string {
	l := map[string]string{
		"app.kubernetes.io/managed-by": "orbit",
		"orbit.dev/organization-id":    organizationID.String(),
		"orbit.dev/project-id":         projectID.String(),
		"orbit.dev/environment-id":     environmentID.String(),
	}
	if applicationID != uuid.Nil {
		l["app.kubernetes.io/name"] = ApplicationName(applicationID)
		l["app.kubernetes.io/instance"] = ApplicationName(applicationID)
		l["orbit.dev/application-id"] = applicationID.String()
	}
	return l
}

// ImageRepository is the immutable-name repository path for an application.
func ImageRepository(imagePrefix string, applicationID uuid.UUID) string {
	return strings.TrimRight(imagePrefix, "/") + "/" + ApplicationName(applicationID)
}

// ImageTag is a content-addressed tag; the deployment still records and
// deploys only the registry-returned digest, never this mutable tag.
func ImageTag(applicationID uuid.UUID, commitSHA string) string {
	s := commitSHA
	if len(s) > 12 {
		s = s[:12]
	}
	return short(applicationID, 12) + "-" + s
}
