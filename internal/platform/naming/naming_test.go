package naming

import (
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"
)

var dnsLabel = regexp.MustCompile("^[a-z0-9]([a-z0-9-]*[a-z0-9])?$")

func TestNamespaceAndApplicationName(t *testing.T) {
	org := uuid.MustParse("11111111-2222-3333-4444-555555555555")
	env := uuid.MustParse("aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee")
	app := uuid.MustParse("12345678-90ab-cdef-1234-567890abcdef")
	ns := Namespace(org, env)
	if ns != "orbit-11111111-aaaaaaaa" {
		t.Errorf("Namespace = %s", ns)
	}
	if len(ns) > 63 || !dnsLabel.MatchString(ns) {
		t.Errorf("namespace is not a valid DNS label: %s", ns)
	}
	if got := ApplicationName(app); got != "app-1234567890ab" {
		t.Errorf("ApplicationName = %s", got)
	}
	if Namespace(org, env) != Namespace(org, env) {
		t.Error("namespace must be deterministic")
	}
}

func TestIngressHost(t *testing.T) {
	app := uuid.MustParse("12345678-90ab-cdef-1234-567890abcdef")
	got := IngressHost("apps.example.com", "my-service", "staging", app)
	if got != "my-service-staging-12345678.apps.example.com" {
		t.Errorf("IngressHost = %s", got)
	}
	long := IngressHost("apps.example.com", "abcdefghijklmnopqrstuvwxyz", "production", app)
	if len(long) > 253 {
		t.Errorf("host too long: %d", len(long))
	}
	if strings.Contains(long, "..") || !strings.HasSuffix(long, ".apps.example.com") {
		t.Errorf("invalid host: %s", long)
	}
	if strings.HasPrefix(long, ".") || strings.Contains(long, "-.") {
		t.Errorf("host has empty label: %s", long)
	}
	fallback := IngressHost("example.com", "", "", app)
	if !strings.HasPrefix(fallback, "app-env-") {
		t.Errorf("fallback host = %s", fallback)
	}
}

func TestImageNamingAndLabels(t *testing.T) {
	app := uuid.MustParse("12345678-90ab-cdef-1234-567890abcdef")
	if got := ImageRepository("registry.local/orbit/", app); got != "registry.local/orbit/app-1234567890ab" {
		t.Errorf("ImageRepository = %s", got)
	}
	if got := ImageTag(app, "abcdef1234567890abcdef1234567890abcdef12"); got != "1234567890ab-abcdef123456" {
		t.Errorf("ImageTag = %s", got)
	}
	if got := ImageTag(app, "short"); got != "1234567890ab-short" {
		t.Errorf("ImageTag short = %s", got)
	}
	org := uuid.New()
	env := uuid.New()
	proj := uuid.New()
	labels := CommonLabels(org, proj, env, app)
	if labels["app.kubernetes.io/managed-by"] != "orbit" {
		t.Errorf("managed-by label missing: %v", labels)
	}
	if labels["orbit.dev/organization-id"] != org.String() || labels["orbit.dev/application-id"] != app.String() {
		t.Errorf("ownership labels missing: %v", labels)
	}
	if labels["app.kubernetes.io/name"] != ApplicationName(app) {
		t.Errorf("application name label mismatch")
	}
	noApp := CommonLabels(org, proj, env, uuid.Nil)
	if _, ok := noApp["orbit.dev/application-id"]; ok {
		t.Error("nil application must not get an application label")
	}
}
