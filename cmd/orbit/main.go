// Command orbit is the Orbit CLI: authenticate, manage per-directory project
// context, deploy, inspect deployments, follow logs, manage environment
// variables and operate the running workload (scale / restart).
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type credentials struct {
	APIURL       string `json:"api_url,omitempty"`
	AccessToken  string `json:"access_token,omitempty"`
	RefreshToken string `json:"refresh_token,omitempty"`
	Email        string `json:"email,omitempty"`
}

type contextFile struct {
	APIURL         string `json:"api_url,omitempty"`
	OrganizationID string `json:"organization_id,omitempty"`
	ProjectID      string `json:"project_id,omitempty"`
	EnvironmentID  string `json:"environment_id,omitempty"`
	ApplicationID  string `json:"application_id,omitempty"`
}

var (
	flagJSON bool
	flagAPI  string
	flagCtx  string
)

const ctxFileName = ".orbit.json"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("orbit", flag.ContinueOnError)
	fs.BoolVar(&flagJSON, "json", false, "print machine-readable JSON")
	fs.StringVar(&flagAPI, "api-url", "", "Orbit API base URL (or ORBIT_API_URL)")
	fs.StringVar(&flagCtx, "context", "", "path to .orbit.json context file")
	fs.Usage = usage
	if err := fs.Parse(args); err != nil {
		return err
	}
	rest := fs.Args()
	if len(rest) == 0 {
		usage()
		return nil
	}
	cmd, rest := rest[0], rest[1:]
	switch cmd {
	case "login":
		return cmdLogin(rest)
	case "register":
		return cmdRegister(rest)
	case "logout":
		return cmdLogout()
	case "whoami", "me":
		return cmdWhoami()
	case "projects":
		return cmdProjects(rest)
	case "init":
		return cmdInit(rest)
	case "deploy":
		return cmdDeploy(rest)
	case "deployments":
		return cmdDeployments(rest)
	case "rollback":
		return cmdRollback(rest)
	case "status":
		return cmdStatus(rest)
	case "logs":
		return cmdLogs(rest)
	case "env":
		return cmdEnv(rest)
	case "scale":
		return cmdScale(rest)
	case "restart":
		return cmdRestart(rest)
	case "version":
		fmt.Println("orbit cli dev")
		return nil
	case "help", "-h", "--help":
		usage()
		return nil
	default:
		return fmt.Errorf("unknown command %q (run 'orbit help')", cmd)
	}
}

func usage() {
	fmt.Print(`"Orbit CLI: ship code, stay in orbit.

Usage: orbit [--api-url URL] [--json] <command> [flags]

Auth:
  login --email E --password P    sign in and store tokens (user config dir)
  register --email E --password P --name N   create account and personal org
  logout                          revoke stored refresh token and delete it
  whoami                          show the signed-in profile

Project context:
  projects [--org ID]             list projects
  init [--organization ID] [--project ID] [--environment ID] [--application ID]
                                  write .orbit.json in the current directory

Deploy and inspect:
  deploy [--app ID] [--env ID] [--branch B] [--commit SHA] [--idempotency-key K]
  deployments [--app ID] [--env ID]
  rollback [--app ID] [--env ID] [--target DEPLOYMENT_ID]
  status [--deployment ID] [--app ID] [--env ID]
  logs [--deployment ID] [--app ID] [--env ID] [--follow] [--tail N]

Environment and runtime:
  env list [--env ID]
  env set KEY=VALUE... [--env ID]
  env unset NAME... [--env ID]
  env set-secret KEY=VALUE... [--env ID]
  scale --app ID --env ID --replicas N
  restart [--app ID] [--env ID]

Flags may precede the command; command flags follow it.
`)
}

func configDir() string {
	if d := os.Getenv("ORBIT_CONFIG_DIR"); d != "" {
		return d
	}
	d, err := os.UserConfigDir()
	if err != nil || d == "" {
		d = os.TempDir()
	}
	return filepath.Join(d, "orbit")
}

func credsPath() string { return filepath.Join(configDir(), "credentials.json") }

func loadCreds() (credentials, error) {
	var c credentials
	raw, err := os.ReadFile(credsPath())
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return c, nil
		}
		return c, err
	}
	if err := json.Unmarshal(raw, &c); err != nil {
		return credentials{}, errors.New("stored credentials are corrupt; run orbit login again")
	}
	return c, nil
}

func saveCreds(c credentials) error {
	if err := os.MkdirAll(configDir(), 0o700); err != nil {
		return err
	}
	raw, _ := json.MarshalIndent(c, "", "  ")
	p := credsPath()
	if err := os.WriteFile(p+".tmp", raw, 0o600); err != nil {
		return err
	}
	return os.Rename(p+".tmp", p)
}

func baseURL(c credentials) string {
	switch {
	case flagAPI != "":
		return strings.TrimRight(flagAPI, "/")
	case os.Getenv("ORBIT_API_URL") != "":
		return strings.TrimRight(os.Getenv("ORBIT_API_URL"), "/")
	case c.APIURL != "":
		return strings.TrimRight(c.APIURL, "/")
	default:
		return "http://localhost:8080"
	}
}

func loadContext() contextFile {
	var ctx contextFile
	path := flagCtx
	if path == "" {
		wd, err := os.Getwd()
		if err != nil {
			return ctx
		}
		path = filepath.Join(wd, ctxFileName)
	}
	raw, err := os.ReadFile(path)
	if err == nil {
		_ = json.Unmarshal(raw, &ctx)
	}
	return ctx
}

type apiClient struct {
	creds credentials
	base  string
	http  *http.Client
}

func newClient() (*apiClient, error) {
	c, err := loadCreds()
	if err != nil {
		return nil, err
	}
	return &apiClient{creds: c, base: baseURL(c), http: &http.Client{Timeout: 60 * time.Second}}, nil
}

type apiError struct {
	Detail struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
	status int
}

func (e *apiError) Error() string {
	if e.Detail.Message != "" {
		return fmt.Sprintf("%s: %s (HTTP %d)", e.Detail.Code, e.Detail.Message, e.status)
	}
	return fmt.Sprintf("HTTP %d", e.status)
}

func (c *apiClient) do(method, path string, body any, out any, headers map[string]string) error {
	var rawBody []byte
	if body != nil {
		var err error
		rawBody, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	for attempt := 1; attempt <= 2; attempt++ {
		req, err := http.NewRequest(method, c.base+path, bytes.NewReader(rawBody))
		if err != nil {
			return err
		}
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-Orbit-Client", "cli")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		if c.creds.AccessToken != "" {
			req.Header.Set("Authorization", "Bearer "+c.creds.AccessToken)
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return fmt.Errorf("API request failed: %w", err)
		}
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
		resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && attempt == 1 && c.creds.RefreshToken != "" && path != "/api/v1/auth/refresh" {
			if rerr := c.refresh(); rerr == nil {
				continue
			}
		}
		if resp.StatusCode >= 300 {
			ae := &apiError{status: resp.StatusCode}
			if json.Unmarshal(payload, ae) == nil && ae.Detail.Message != "" {
				return ae
			}
			msg := strings.TrimSpace(string(payload))
			if len(msg) > 300 {
				msg = msg[:300]
			}
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, msg)
		}
		if out != nil && len(payload) > 0 {
			if err := json.Unmarshal(payload, out); err != nil {
				return fmt.Errorf("decode response: %w", err)
			}
		}
		return nil
	}
	return errors.New("request failed after token refresh")
}

type authResult struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	User         struct {
		ID          string `json:"id"`
		Email       string `json:"email"`
		DisplayName string `json:"display_name"`
	} `json:"user"`
}

func (c *apiClient) refresh() error {
	raw, _ := json.Marshal(map[string]string{"refresh_token": c.creds.RefreshToken})
	req, err := http.NewRequest(http.MethodPost, c.base+"/api/v1/auth/refresh", bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Orbit-Client", "cli")
	resp, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("refresh rejected (HTTP %d)", resp.StatusCode)
	}
	var out authResult
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return err
	}
	if out.AccessToken == "" {
		return errors.New("refresh returned no access token")
	}
	c.creds.AccessToken = out.AccessToken
	if out.RefreshToken != "" {
		c.creds.RefreshToken = out.RefreshToken
	}
	return saveCreds(c.creds)
}

func outputJSON(v any) {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	_ = enc.Encode(v)
}

func printValue(v any) {
	if flagJSON {
		outputJSON(v)
		return
	}
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Println(string(b))
}

func cmdLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ContinueOnError)
	email := fs.String("email", "", "account email")
	password := fs.String("password", "", "account password")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *email == "" || *password == "" {
		return errors.New("login requires --email and --password")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var out authResult
	if err := c.do(http.MethodPost, "/api/v1/auth/login", map[string]string{"email": *email, "password": *password}, &out, nil); err != nil {
		return err
	}
	if out.AccessToken == "" || out.RefreshToken == "" {
		return errors.New("login response did not include CLI tokens")
	}
	c.creds.APIURL, c.creds.AccessToken, c.creds.RefreshToken, c.creds.Email = c.base, out.AccessToken, out.RefreshToken, *email
	if err := saveCreds(c.creds); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(map[string]any{"email": *email, "api_url": c.base, "expires_in": out.ExpiresIn})
		return nil
	}
	fmt.Println("logged in as", *email, "against", c.base)
	return nil
}

func cmdRegister(args []string) error {
	fs := flag.NewFlagSet("register", flag.ContinueOnError)
	email := fs.String("email", "", "email")
	password := fs.String("password", "", "password (12-128 chars)")
	name := fs.String("name", "", "display name")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *email == "" || *password == "" || *name == "" {
		return errors.New("register requires --email, --password and --name")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var out authResult
	if err := c.do(http.MethodPost, "/api/v1/auth/register", map[string]string{"email": *email, "password": *password, "display_name": *name}, &out, nil); err != nil {
		return err
	}
	if out.AccessToken == "" || out.RefreshToken == "" {
		return errors.New("register response did not include CLI tokens")
	}
	c.creds.APIURL, c.creds.AccessToken, c.creds.RefreshToken, c.creds.Email = c.base, out.AccessToken, out.RefreshToken, *email
	if err := saveCreds(c.creds); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(map[string]any{"email": *email, "api_url": c.base})
		return nil
	}
	fmt.Println("registered and logged in as", *email)
	return nil
}

func cmdLogout() error {
	c, err := newClient()
	if err != nil {
		return err
	}
	if c.creds.RefreshToken != "" {
		_ = c.do(http.MethodPost, "/api/v1/auth/logout", map[string]string{"refresh_token": c.creds.RefreshToken}, nil, nil)
	}
	_ = os.Remove(credsPath())
	fmt.Println("logged out")
	return nil
}

func cmdWhoami() error {
	c, err := newClient()
	if err != nil {
		return err
	}
	var out map[string]any
	if err := c.do(http.MethodGet, "/api/v1/auth/me", nil, &out, nil); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(out)
		return nil
	}
	fmt.Println(out["display_name"], "<"+fmt.Sprint(out["email"])+">")
	if orgs, ok := out["organizations"].([]any); ok {
		for _, o := range orgs {
			if m, ok := o.(map[string]any); ok {
				fmt.Println(" org", m["id"], m["name"], "role="+fmt.Sprint(m["role"]))
			}
		}
	}
	return nil
}

func cmdProjects(args []string) error {
	fs := flag.NewFlagSet("projects", flag.ContinueOnError)
	org := fs.String("org", "", "organization ID filter")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	path := "/api/v1/projects?limit=100"
	if *org != "" {
		path += "&organization_id=" + url.QueryEscape(*org)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := c.do(http.MethodGet, path, nil, &out, nil); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(out)
		return nil
	}
	for _, p := range out.Items {
		fmt.Println(p["id"], p["slug"], p["name"], "org="+fmt.Sprint(p["organization_id"]))
	}
	return nil
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	org := fs.String("organization", "", "organization ID")
	project := fs.String("project", "", "project ID")
	env := fs.String("environment", "", "default environment ID")
	app := fs.String("application", "", "application ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, _ := newClient()
	base := "http://localhost:8080"
	if c != nil {
		base = c.base
	}
	existing := loadContext()
	ctx := existing
	ctx.APIURL = base
	if *org != "" {
		ctx.OrganizationID = *org
	}
	if *project != "" {
		ctx.ProjectID = *project
	}
	if *env != "" {
		ctx.EnvironmentID = *env
	}
	if *app != "" {
		ctx.ApplicationID = *app
	}
	path := flagCtx
	if path == "" {
		path = ctxFileName
	}
	raw, _ := json.MarshalIndent(ctx, "", "  ")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(ctx)
		return nil
	}
	fmt.Println("wrote", path)
	return nil
}

func idsFromFlagsOrContext(app, env string) (string, string) {
	ctx := loadContext()
	if app == "" {
		app = ctx.ApplicationID
	}
	if env == "" {
		env = ctx.EnvironmentID
	}
	return app, env
}

func cmdDeploy(args []string) error {
	fs := flag.NewFlagSet("deploy", flag.ContinueOnError)
	app := fs.String("app", "", "application ID")
	env := fs.String("env", "", "environment ID")
	branch := fs.String("branch", "", "git branch (defaults to application branch)")
	commit := fs.String("commit", "", "40-character commit SHA")
	idem := fs.String("idempotency-key", "", "idempotency key")
	if err := fs.Parse(args); err != nil {
		return err
	}
	appID, envID := idsFromFlagsOrContext(*app, *env)
	if appID == "" || envID == "" {
		return errors.New("deploy requires --app and --env (or an .orbit.json context)")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	body := map[string]any{"environment_id": envID}
	if *branch != "" {
		body["branch"] = *branch
	}
	if *commit != "" {
		body["commit_sha"] = *commit
	}
	key := *idem
	if key == "" {
		key = fmt.Sprintf("cli-%d", time.Now().UnixNano())
	}
	var out map[string]any
	if err := c.do(http.MethodPost, "/api/v1/applications/"+url.PathEscape(appID)+"/deployments", body, &out, map[string]string{"Idempotency-Key": key}); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(out)
		return nil
	}
	fmt.Println("deployment", out["id"], "status="+fmt.Sprint(out["status"]), "release=#"+fmt.Sprint(out["release_number"]))
	return nil
}

func cmdDeployments(args []string) error {
	fs := flag.NewFlagSet("deployments", flag.ContinueOnError)
	app := fs.String("app", "", "application ID")
	env := fs.String("env", "", "environment ID filter")
	if err := fs.Parse(args); err != nil {
		return err
	}
	appID, _ := idsFromFlagsOrContext(*app, "")
	if appID == "" {
		return errors.New("deployments requires --app (or an .orbit.json context)")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	path := "/api/v1/applications/" + url.PathEscape(appID) + "/deployments?limit=50"
	if *env != "" {
		path += "&environment_id=" + url.QueryEscape(*env)
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := c.do(http.MethodGet, path, nil, &out, nil); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(out)
		return nil
	}
	for _, d := range out.Items {
		sha := fmt.Sprint(d["commit_sha"])
		if len(sha) > 12 {
			sha = sha[:12]
		}
		fmt.Println(d["id"], "release=#"+fmt.Sprint(d["release_number"]), "kind="+fmt.Sprint(d["kind"]), "status="+fmt.Sprint(d["status"]), "branch="+fmt.Sprint(d["branch"]), "commit="+sha)
	}
	return nil
}

func cmdRollback(args []string) error {
	fs := flag.NewFlagSet("rollback", flag.ContinueOnError)
	app := fs.String("app", "", "application ID")
	env := fs.String("env", "", "environment ID")
	target := fs.String("target", "", "target deployment ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	appID, envID := idsFromFlagsOrContext(*app, *env)
	if appID == "" || envID == "" {
		return errors.New("rollback requires --app and --env (or .orbit.json context)")
	}
	body := map[string]any{"environment_id": envID}
	if *target != "" {
		body["target_deployment_id"] = *target
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var out map[string]any
	if err := c.do(http.MethodPost, "/api/v1/applications/"+url.PathEscape(appID)+"/rollback", body, &out, map[string]string{"Idempotency-Key": fmt.Sprintf("cli-rb-%d", time.Now().UnixNano())}); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(out)
		return nil
	}
	fmt.Println("rollback deployment", out["id"], "status="+fmt.Sprint(out["status"]))
	return nil
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	dep := fs.String("deployment", "", "deployment ID")
	app := fs.String("app", "", "application ID")
	env := fs.String("env", "", "environment ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	if *dep != "" {
		var out map[string]any
		if err := c.do(http.MethodGet, "/api/v1/deployments/"+url.PathEscape(*dep), nil, &out, nil); err != nil {
			return err
		}
		if flagJSON {
			outputJSON(out)
			return nil
		}
		fmt.Println("deployment", out["id"], "status="+fmt.Sprint(out["status"]), "release=#"+fmt.Sprint(out["release_number"]), "kind="+fmt.Sprint(out["kind"]))
		if u, _ := out["ingress_url"].(string); u != "" {
			fmt.Println("url:", u)
		}
		if r, _ := out["status_reason"].(string); r != "" {
			fmt.Println("reason:", r)
		}
		return nil
	}
	appID, envID := idsFromFlagsOrContext(*app, *env)
	if appID == "" || envID == "" {
		return errors.New("status requires --deployment or --app and --env (or context)")
	}
	var out map[string]any
	if err := c.do(http.MethodGet, "/api/v1/applications/"+url.PathEscape(appID)+"/runtime?environment_id="+url.QueryEscape(envID), nil, &out, nil); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(out)
		return nil
	}
	fmt.Println("application", appID, "environment", envID, "desired_replicas="+fmt.Sprint(out["desired_replicas"]))
	if cur, ok := out["current_deployment"].(map[string]any); ok {
		fmt.Println("current deployment", cur["id"], "status="+fmt.Sprint(cur["status"]), "release=#"+fmt.Sprint(cur["release_number"]))
		if u, _ := cur["ingress_url"].(string); u != "" {
			fmt.Println("url:", u)
		}
	} else {
		fmt.Println("no current deployment")
	}
	if live, ok := out["live_status"].(map[string]any); ok {
		fmt.Println("live: exists="+fmt.Sprint(live["exists"]), "ready="+fmt.Sprint(live["ready"]), "available="+fmt.Sprint(live["available_replicas"])+"/"+fmt.Sprint(live["desired_replicas"]), "message="+fmt.Sprint(live["message"]))
	}
	if e, _ := out["live_error"].(string); e != "" {
		fmt.Println("live status unavailable:", e)
	}
	return nil
}

func cmdLogs(args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	dep := fs.String("deployment", "", "deployment ID")
	app := fs.String("app", "", "application ID")
	env := fs.String("env", "", "environment ID")
	follow := fs.Bool("follow", false, "follow the deployment stream (SSE)")
	tail := fs.Int("tail", 100, "tail lines")
	if err := fs.Parse(args); err != nil {
		return err
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	if *dep == "" {
		appID, envID := idsFromFlagsOrContext(*app, *env)
		if appID == "" || envID == "" {
			return errors.New("logs requires --deployment, or --app and --env (or context)")
		}
		return c.stream("/api/v1/applications/" + url.PathEscape(appID) + "/runtime/logs?environment_id=" + url.QueryEscape(envID) + "&tail=" + fmt.Sprint(*tail))
	}
	if *follow {
		return c.stream("/api/v1/deployments/" + url.PathEscape(*dep) + "/stream?tail=" + fmt.Sprint(*tail))
	}
	var out struct {
		Items []map[string]any `json:"items"`
	}
	if err := c.do(http.MethodGet, "/api/v1/deployments/"+url.PathEscape(*dep)+"/logs?tail="+fmt.Sprint(*tail), nil, &out, nil); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(out)
		return nil
	}
	for _, l := range out.Items {
		fmt.Println("["+fmt.Sprint(l["stream"])+"]", l["message"])
	}
	return nil
}

func (c *apiClient) stream(path string) error {
	req, err := http.NewRequest(http.MethodGet, c.base+path, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.creds.AccessToken)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := (&http.Client{Timeout: 0}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("stream failed (HTTP %d): %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	event := ""
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "event:") {
			event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			continue
		}
		if !strings.HasPrefix(line, "data:") {
			continue
		}
		data := strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		if event == "error" || event == "unavailable" {
			fmt.Fprintln(os.Stderr, "stream:", data)
			continue
		}
		if flagJSON {
			fmt.Println(data)
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(data), &m) == nil {
			if msg, ok := m["message"].(string); ok {
				if m["pod_name"] != nil {
					fmt.Println("["+fmt.Sprint(m["pod_name"])+"]", msg)
				} else {
					fmt.Println(msg)
				}
				continue
			}
		}
		fmt.Println(data)
	}
	return sc.Err()
}

func cmdEnv(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: orbit env list|set|unset|set-secret [--env ID]")
	}
	ctx := loadContext()
	envID := ctx.EnvironmentID
	fs := flag.NewFlagSet("env", flag.ContinueOnError)
	env := fs.String("env", "", "environment ID")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if *env != "" {
		envID = *env
	}
	if envID == "" {
		return errors.New("environment ID is required; set it with 'orbit init --environment' or --env")
	}
	rest := fs.Args()
	c, err := newClient()
	if err != nil {
		return err
	}
	base := "/api/v1/environments/" + url.PathEscape(envID) + "/variables"
	switch args[0] {
	case "list":
		var out struct {
			Items []map[string]any `json:"items"`
		}
		if err := c.do(http.MethodGet, base, nil, &out, nil); err != nil {
			return err
		}
		if flagJSON {
			outputJSON(out)
			return nil
		}
		for _, e := range out.Items {
			kind := fmt.Sprint(e["kind"])
			val := "(secret)"
			if kind != "secret" {
				if s, ok := e["value"].(string); ok {
					val = s
				}
			}
			fmt.Println(e["name"], "kind="+kind, "value="+val)
		}
		return nil
	case "set", "set-secret":
		if len(rest) == 0 {
			return errors.New("env " + args[0] + " requires KEY=VALUE pairs")
		}
		values := map[string]string{}
		for _, kv := range rest {
			k, v, ok := strings.Cut(kv, "=")
			if !ok || k == "" {
				return fmt.Errorf("invalid assignment %q (expected KEY=VALUE)", kv)
			}
			values[k] = v
		}
		field := "variables"
		if args[0] == "set-secret" {
			field = "secrets"
		}
		var out map[string]any
		if err := c.do(http.MethodPut, base, map[string]any{field: values}, &out, nil); err != nil {
			return err
		}
		if flagJSON {
			outputJSON(out)
			return nil
		}
		fmt.Println("updated", len(values), field)
		return nil
	case "unset":
		if len(rest) == 0 {
			return errors.New("env unset requires at least one NAME")
		}
		for _, name := range rest {
			if err := c.do(http.MethodDelete, base+"/"+url.PathEscape(name), nil, nil, nil); err != nil {
				return err
			}
		}
		if flagJSON {
			outputJSON(map[string]any{"removed": rest})
			return nil
		}
		fmt.Println("removed", strings.Join(rest, ", "))
		return nil
	default:
		return fmt.Errorf("unknown env subcommand %q (use list, set, set-secret, unset)", args[0])
	}
}

func cmdScale(args []string) error {
	fs := flag.NewFlagSet("scale", flag.ContinueOnError)
	app := fs.String("app", "", "application ID")
	env := fs.String("env", "", "environment ID")
	replicas := fs.Int("replicas", -1, "desired replicas (0-50)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	appID, envID := idsFromFlagsOrContext(*app, *env)
	if appID == "" || envID == "" || *replicas < 0 {
		return errors.New("scale requires --app, --env and --replicas")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var out map[string]any
	if err := c.do(http.MethodPost, "/api/v1/applications/"+url.PathEscape(appID)+"/scale", map[string]any{"environment_id": envID, "replicas": *replicas}, &out, nil); err != nil {
		return err
	}
	printValue(out)
	return nil
}

func cmdRestart(args []string) error {
	fs := flag.NewFlagSet("restart", flag.ContinueOnError)
	app := fs.String("app", "", "application ID")
	env := fs.String("env", "", "environment ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	appID, envID := idsFromFlagsOrContext(*app, *env)
	if appID == "" || envID == "" {
		return errors.New("restart requires --app and --env (or context)")
	}
	c, err := newClient()
	if err != nil {
		return err
	}
	var out map[string]any
	if err := c.do(http.MethodPost, "/api/v1/applications/"+url.PathEscape(appID)+"/restart", map[string]any{"environment_id": envID}, &out, nil); err != nil {
		return err
	}
	if flagJSON {
		outputJSON(out)
		return nil
	}
	fmt.Println("restart requested; deployment", out["id"], "status="+fmt.Sprint(out["status"]))
	return nil
}
