//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"regexp"
	goruntime "runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	dockerclient "github.com/moby/moby/client"

	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
	"github.com/behzodhalil/yawl/internal/seal"
	"github.com/behzodhalil/yawl/internal/server/templates"
	"github.com/behzodhalil/yawl/internal/spec"
)

const (
	templateDeployTimeout     = 25 * time.Minute
	templateRouteTimeout      = time.Minute
	authentikBootstrapTimeout = 3 * time.Minute
	templateTimeReserve       = 30 * time.Minute
	browserSecretAlphabet     = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
	templatesEnv              = "/api/environments/e2e/production"
	testOwnerEmail            = "owner@example.org"
	appTablesSQL              = "SELECT count(*) FROM information_schema.tables WHERE table_schema NOT IN ('pg_catalog', 'information_schema')"
	appTablesMySQL            = "SELECT count(*) FROM information_schema.tables WHERE table_schema = 'app'"
)

var withoutRedirects = &http.Client{Timeout: 30 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

var healthRefusedWithoutToken = map[string]string{
	"postgrest": "PostgREST has no anonymous role, so every request without a JWT is refused",
}

var databaseEmptyUntilFirstVisit = map[string]string{
	"postgrest": "PostgREST serves the owner's own tables and makes none",
	"matomo":    "Matomo writes its tables in the web setup the owner runs",
}

var amd64Only = map[string]string{"mattermost": "Mattermost publishes its image for amd64 only"}

type templateService struct {
	Name       string        `json:"name"`
	Kind       string        `json:"kind"`
	HealthPath string        `json:"health_path"`
	Volumes    []spec.Volume `json:"volumes"`
}

type templateValues struct {
	services  []templateService
	answers   map[string]string
	generated map[string]string
}

var templateChecks = map[string]func(t *testing.T, v templateValues){
	"hasura": func(t *testing.T, v templateValues) {
		gated(t, "hasura", "POST", "/v1/metadata", `{"type":"export_metadata","args":{}}`, "X-Hasura-Admin-Secret", v.generated["HASURA_GRAPHQL_ADMIN_SECRET"])
	},
	"postgrest": func(t *testing.T, v templateValues) {
		wantStatus(t, "postgrest", "GET", "/", "", nil, http.StatusUnauthorized)
	},
	"typesense": func(t *testing.T, v templateValues) {
		gated(t, "typesense", "GET", "/collections", "", "X-TYPESENSE-API-KEY", v.generated["TYPESENSE_API_KEY"])
	},
	"qdrant": func(t *testing.T, v templateValues) {
		gated(t, "qdrant", "GET", "/collections", "", "api-key", v.generated["QDRANT__SERVICE__API_KEY"])
	},
	"litellm": func(t *testing.T, v templateValues) {
		gated(t, "litellm", "GET", "/key/list", "", "Authorization", "Bearer "+v.generated["LITELLM_MASTER_KEY"])
	},
	"paperless-ngx": func(t *testing.T, v templateValues) {
		gated(t, "paperless-ngx", "GET", "/api/documents/", "", "Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("admin:"+v.generated["PAPERLESS_ADMIN_PASSWORD"])))
	},
	"ntfy": func(t *testing.T, v templateValues) {
		wantStatus(t, "ntfy", "POST", "/yawl-e2e", "hello", nil, http.StatusForbidden)
	},
	"unleash": func(t *testing.T, v templateValues) {
		wantStatus(t, "unleash", "POST", "/auth/simple/login", `{"username":"admin","password":"unleash4all"}`, map[string]string{"Content-Type": "application/json"}, http.StatusUnauthorized)
		wantStatus(t, "unleash", "POST", "/auth/simple/login", `{"username":"admin","password":"`+v.generated["UNLEASH_DEFAULT_ADMIN_PASSWORD"]+`"}`, map[string]string{"Content-Type": "application/json"}, http.StatusOK)
	},
	"gitea": func(t *testing.T, v templateValues) {
		wantStatus(t, "gitea", "GET", "/api/v1/version", "", nil, http.StatusOK)
	},
	"forgejo": func(t *testing.T, v templateValues) {
		wantStatus(t, "forgejo", "GET", "/api/v1/version", "", nil, http.StatusOK)
	},
	"stirling-pdf": func(t *testing.T, v templateValues) {
		json := map[string]string{"Content-Type": "application/json"}
		wantStatus(t, "stirling-pdf", "POST", "/api/v1/auth/login", `{"username":"admin","password":"stirling"}`, json, http.StatusUnauthorized)
		wantStatus(t, "stirling-pdf", "POST", "/api/v1/auth/login", `{"username":"admin","password":"`+v.generated["SECURITY_INITIALLOGIN_PASSWORD"]+`"}`, json, http.StatusOK)
	},
	"grafana-loki": func(t *testing.T, v templateValues) {
		basic := func(pw string) map[string]string {
			return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte("admin:"+pw))}
		}
		wantStatus(t, "grafana", "GET", "/api/user", "", basic("admin"), http.StatusUnauthorized)
		wantStatus(t, "grafana", "GET", "/api/user", "", basic(v.generated["GF_SECURITY_ADMIN_PASSWORD"]), http.StatusOK)
	},
	"wordpress": func(t *testing.T, v templateValues) {
		pw := browserSecret()
		form := url.Values{"weblog_title": {"Yawl"}, "user_name": {"owner"}, "admin_password": {pw}, "admin_password2": {pw}, "admin_email": {testOwnerEmail}, "blog_public": {"0"}, "language": {""}}
		wantStatus(t, "wordpress", "POST", "/wp-admin/install.php?step=2", form.Encode(), map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusOK)
		if body := bodyAt(t, "wordpress", "/wp-admin/install.php"); !strings.Contains(body, "Already Installed") {
			t.Fatalf("the installer is still served after the install: %.300s", body)
		}
	},
	"bookstack": func(t *testing.T, v templateValues) {
		if to := bookstackLogin(t, "admin@admin.com", "password"); !strings.HasSuffix(to, "/login") {
			t.Fatalf("the default admin logs in: sent to %q", to)
		}
		if to := bookstackLogin(t, testOwnerEmail, v.generated["BOOKSTACK_ADMIN_PASSWORD"]); strings.HasSuffix(to, "/login") {
			t.Fatalf("the seeded admin does not log in: sent to %q", to)
		}
		wantRows(t, v, "bookstack-db", "SELECT count(*) FROM users WHERE email = 'admin@admin.com'", "0")
		wantRows(t, v, "bookstack-db", "SELECT count(*) FROM users WHERE email = '"+testOwnerEmail+"'", "1")
	},
	"authentik": func(t *testing.T, v templateValues) {
		wantRowsWithin(t, v, "authentik-db", "SELECT u.email || ' ' || (d.password LIKE 'pbkdf2%') FROM authentik_stages_password_passworddevice d JOIN authentik_core_user u ON u.id = d.user_id WHERE u.username = 'akadmin'", testOwnerEmail+" true", authentikBootstrapTimeout)
	},
	"wiki-js": func(t *testing.T, v templateValues) {
		site := databaseQuery(t, v.services[0], "SELECT id FROM wiki.sites LIMIT 1")
		local := databaseQuery(t, v.services[0], "SELECT id FROM wiki.authentication WHERE module = 'local'")
		login := func(email, password string) string {
			return `{"strategyId":"` + local + `","username":"` + email + `","password":"` + password + `"}`
		}
		json := map[string]string{"Content-Type": "application/json"}
		wantStatus(t, "wiki-js", "PUT", "/_api/sites/"+site+"/auth/login", login("admin@example.com", "12345678"), json, http.StatusBadRequest)
		wantStatus(t, "wiki-js", "PUT", "/_api/sites/"+site+"/auth/login", login(testOwnerEmail, v.generated["ADMIN_PASS"]), json, http.StatusOK)
		wantRows(t, v, "wiki-js-db", "SELECT count(*) FROM wiki.users WHERE email = '"+testOwnerEmail+"'", "1")
	},
	"open-webui": func(t *testing.T, v templateValues) {
		wantRows(t, v, "open-webui-db", `SELECT count(*) FROM "user" WHERE role = 'admin' AND email = '`+testOwnerEmail+"'", "1")
	},
	"planka": func(t *testing.T, v templateValues) {
		wantRows(t, v, "planka-db", "SELECT count(*) FROM user_account WHERE email = '"+testOwnerEmail+"'", "1")
	},
}

func browserSecret() string {
	b := make([]byte, 32)
	for i := range b {
		b[i] = browserSecretAlphabet[rand.IntN(len(browserSecretAlphabet))]
	}
	return string(b)
}

func templateIDs() []string {
	if list := os.Getenv("YAWL_E2E_TEMPLATES"); list != "" {
		return strings.Split(list, ",")
	}
	var ids []string
	for _, tp := range templates.All() {
		ids = append(ids, tp.ID)
	}
	return ids
}

func sslipHost(service string) string { return service + "-production.127-0-0-1.sslip.io" }

func testAnswer(t *testing.T, v templates.Var) string {
	service := v.Service
	if name, _, ok := strings.Cut(v.Label, "'s address"); ok {
		service = name
	}
	switch {
	case strings.Contains(v.Label, "email"):
		return testOwnerEmail
	case strings.Contains(v.Label, "without https://"):
		return sslipHost(service)
	case strings.Contains(v.Label, "with https://"):
		return "https://" + sslipHost(service)
	}
	t.Fatalf("no test answer for %s on %s: %q", v.Key, v.Service, v.Label)
	return ""
}

func throughAddress(service, method, path, body string, header map[string]string) (int, string, error) {
	req, _ := http.NewRequest(method, "http://127.0.0.1"+path, strings.NewReader(body))
	req.Host = sslipHost(service)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := withoutRedirects.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode/100 == 3 {
		return res.StatusCode, "Location: " + res.Header.Get("Location") + "\n" + string(b), nil
	}
	return res.StatusCode, string(b), nil
}

func wantStatus(t *testing.T, service, method, path, body string, header map[string]string, want int) {
	t.Helper()
	code, got, err := throughAddress(service, method, path, body, header)
	if err != nil || code != want {
		t.Fatalf("%s %s%s: %d %v, want %d: %.300s", method, service, path, code, err, want, got)
	}
	t.Logf("%s %s%s answers %d", method, service, path, code)
}

func gated(t *testing.T, service, method, path, body, header, key string) {
	t.Helper()
	if code, got, err := throughAddress(service, method, path, body, nil); err != nil || code == http.StatusOK || code >= 500 {
		t.Fatalf("%s %s%s without %s: %d %v: %.300s", method, service, path, header, code, err, got)
	} else {
		t.Logf("%s %s%s without %s answers %d", method, service, path, header, code)
	}
	wantStatus(t, service, method, path, body, map[string]string{header: key, "Content-Type": "application/json"}, http.StatusOK)
}

func bookstackLogin(t *testing.T, email, password string) string {
	t.Helper()
	var cookies []*http.Cookie
	send := func(method, body string) *http.Response {
		req, _ := http.NewRequest(method, "http://127.0.0.1/login", strings.NewReader(body))
		req.Host = sslipHost("bookstack")
		if body != "" {
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		for _, c := range cookies {
			req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
		}
		res, err := withoutRedirects.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	res := send("GET", "")
	cookies = res.Cookies()
	page, _ := io.ReadAll(res.Body)
	res.Body.Close()
	token := regexp.MustCompile(`name="_token" value="([^"]+)"`).FindSubmatch(page)
	if token == nil {
		t.Fatalf("no CSRF token on the login page: %.300s", page)
	}
	res = send("POST", url.Values{"_token": {string(token[1])}, "email": {email}, "password": {password}}.Encode())
	res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Fatalf("bookstack login as %s: %d", email, res.StatusCode)
	}
	t.Logf("bookstack login as %s: sent to %s", email, res.Header.Get("Location"))
	return res.Header.Get("Location")
}

func bodyAt(t *testing.T, service, path string) string {
	t.Helper()
	_, body, err := throughAddress(service, "GET", path, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func databaseQuery(t *testing.T, db templateService, sql string) string {
	t.Helper()
	pw, err := run(t, "", "env", "reveal", db.Name, "PASSWORD")
	if err != nil {
		t.Fatalf("reveal %s: %v", db.Name, err)
	}
	pw = strings.TrimSpace(pw)
	switch spec.Kind(db.Kind) {
	case spec.KindPostgres:
		return pgOut(t, db.Name, pw, sql)
	case spec.KindMySQL:
		return mysqlRun(t, db.Name, pw, sql)
	}
	rt, _ := runtime.NewDocker()
	var out bytes.Buffer
	exit, stderr, err := rt.RunOnce(context.Background(), runtime.ContainerSpec{Image: "mariadb:11.4", Network: "yawl-e2e-production",
		Env: []string{"MYSQL_PWD=" + pw}, Cmd: []string{"mariadb", "-h", db.Name, "-u", "app", "app", "-N", "-e", sql}}, nil, &out)
	if err != nil || exit != 0 {
		t.Fatalf("mariadb %q: exit %d %s %v", sql, exit, stderr, err)
	}
	return strings.TrimSpace(out.String())
}

func wantRows(t *testing.T, v templateValues, db, sql, want string) {
	t.Helper()
	wantRowsWithin(t, v, db, sql, want, 0)
}

func wantRowsWithin(t *testing.T, v templateValues, db, sql, want string, wait time.Duration) {
	t.Helper()
	i := slices.IndexFunc(v.services, func(s templateService) bool { return s.Name == db })
	deadline := time.Now().Add(wait)
	got := databaseQuery(t, v.services[i], sql)
	for got != want && time.Now().Before(deadline) {
		time.Sleep(5 * time.Second)
		got = databaseQuery(t, v.services[i], sql)
	}
	if got != want {
		t.Fatalf("%s: %q gives %q, want %q", db, sql, got, want)
	}
	t.Logf("%s: %s = %s", db, sql, want)
}

func (b *box) sealedVar(t *testing.T, service, key, value string) {
	t.Helper()
	var keys struct {
		Agent    string `json:"agent_pubkey"`
		Recovery string `json:"recovery_pubkey"`
	}
	path := "/api/services/e2e/production/" + service
	if code := b.api("GET", path+"/keys", &keys); code != 200 {
		t.Fatalf("keys of %s: %d", service, code)
	}
	agentKey, err := seal.ParsePublicKey(keys.Agent)
	if err != nil {
		t.Fatal(err)
	}
	recoveryKey, err := seal.ParsePublicKey(keys.Recovery)
	if err != nil {
		t.Fatal(err)
	}
	agentBox, _ := seal.Seal(agentKey, []byte(value))
	recoveryBox, _ := seal.Seal(recoveryKey, []byte(value))
	if code := b.apiBody("PUT", path+"/env/"+key, map[string]any{"agent_box": agentBox, "recovery_box": recoveryBox, "build": false}, nil); code/100 != 2 {
		t.Fatalf("set %s on %s: %d", key, service, code)
	}
}

func (b *box) deployLive(t *testing.T, service string) {
	t.Helper()
	var dep struct {
		ID string `json:"deploy_id"`
	}
	if code := b.apiBody("POST", "/api/services/e2e/production/"+service+"/deploys", map[string]string{"commit": ""}, &dep); code/100 != 2 {
		t.Fatalf("deploy %s: %d", service, code)
	}
	start := time.Now()
	for {
		var v struct{ State, Cause string }
		b.api("GET", "/api/deploys/"+dep.ID, &v)
		switch v.State {
		case "live":
			t.Logf("%s live in %s", service, time.Since(start).Round(time.Second))
			return
		case "failed", "rolled_back", "superseded":
			t.Fatalf("%s %s: %s\n%s", service, v.State, v.Cause, serviceLogs(service))
		}
		if time.Since(start) > templateDeployTimeout {
			t.Fatalf("%s still %s after %s\n%s", service, v.State, templateDeployTimeout, serviceLogs(service))
		}
		time.Sleep(2 * time.Second)
	}
}

func serviceLogs(service string) string {
	ctx := context.Background()
	rt, err := runtime.NewDocker()
	if err != nil {
		return err.Error()
	}
	res, err := rt.C.ContainerList(ctx, dockerclient.ContainerListOptions{All: true,
		Filters: make(dockerclient.Filters).Add("label", "yawl.project=e2e").Add("label", "yawl.service="+service)})
	if err != nil {
		return err.Error()
	}
	var out strings.Builder
	for _, c := range res.Items {
		tail, _ := rt.Tail(ctx, c.ID, 40)
		out.WriteString("--- " + strings.Join(c.Names, ",") + "\n" + tail + "\n")
	}
	return out.String()
}

func (b *box) dropTemplate(t *testing.T, services []templateService) {
	ctx := context.Background()
	rt, err := runtime.NewDocker()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range services {
		b.apiBody("DELETE", "/api/services/e2e/production/"+s.Name, map[string]string{"confirm": s.Name}, nil)
	}
	for _, s := range services {
		res, _ := rt.C.ContainerList(ctx, dockerclient.ContainerListOptions{All: true,
			Filters: make(dockerclient.Filters).Add("label", "yawl.project=e2e").Add("label", "yawl.service="+s.Name)})
		for _, c := range res.Items {
			rt.C.ContainerRemove(ctx, c.ID, dockerclient.ContainerRemoveOptions{Force: true, RemoveVolumes: true})
		}
		if spec.IsDatabase(spec.Kind(s.Kind)) {
			rt.Remove(ctx, "yawl-e2e-production-"+s.Name)
			rt.C.VolumeRemove(ctx, "yawl-e2e-production-"+s.Name+"-data", dockerclient.VolumeRemoveOptions{Force: true})
		}
		for _, v := range s.Volumes {
			if name, err := proto.VolumeName("e2e", "production", s.Name, v.Name); err == nil {
				rt.C.VolumeRemove(ctx, name, dockerclient.VolumeRemoveOptions{Force: true})
			}
		}
	}
}

func (b *box) installTemplate(t *testing.T, id string) {
	if why, ok := amd64Only[id]; ok && goruntime.GOARCH != "amd64" {
		t.Skipf("%s; Yawl refuses it on this %s server", why, goruntime.GOARCH)
	}
	var tp struct {
		Services []templateService `json:"services"`
		Vars     []templates.Var   `json:"vars"`
	}
	if code := b.api("GET", "/api/templates/"+id, &tp); code != 200 {
		t.Fatalf("template %s: %d", id, code)
	}
	b.dropTemplate(t, tp.Services)
	t.Cleanup(func() { b.dropTemplate(t, tp.Services) })
	var plan struct{ Changes []struct{ Op, Name string } }
	if code := b.apiBody("POST", templatesEnv+"/templates/"+id+"?dry=1", nil, &plan); code != 200 || len(plan.Changes) < len(tp.Services) {
		t.Fatalf("plan %s: %d %+v", id, code, plan)
	}
	if slices.ContainsFunc(tp.Vars, func(v templates.Var) bool { return v.Kind != "ref" }) {
		var keys struct {
			Agent    string `json:"agent_pubkey"`
			Recovery string `json:"recovery_pubkey"`
		}
		if code := b.api("GET", templatesEnv+"/keys", &keys); code != 200 || keys.Agent == "" || keys.Recovery == "" {
			t.Fatalf("environment keys: %d %+v", code, keys)
		}
	}
	if code := b.apiBody("POST", templatesEnv+"/templates/"+id, nil, nil); code != 200 {
		t.Fatalf("install %s: %d", id, code)
	}
	values := templateValues{services: tp.Services, answers: map[string]string{}, generated: map[string]string{}}
	for _, v := range tp.Vars {
		switch v.Kind {
		case "ref":
			if code := b.apiBody("PUT", "/api/services/e2e/production/"+v.Service+"/env/"+v.Key, map[string]string{"ref": v.Value}, nil); code/100 != 2 {
				t.Fatalf("ref %s on %s: %d", v.Key, v.Service, code)
			}
		case "generate":
			if values.generated[v.Key] == "" {
				values.generated[v.Key] = browserSecret()
			}
			b.sealedVar(t, v.Service, v.Key, values.generated[v.Key])
		case "ask":
			values.answers[v.Key] = testAnswer(t, v)
			b.sealedVar(t, v.Service, v.Key, values.answers[v.Key])
		default:
			b.sealedVar(t, v.Service, v.Key, v.Value)
		}
	}
	for _, databases := range []bool{true, false} {
		for _, s := range tp.Services {
			if spec.IsDatabase(spec.Kind(s.Kind)) == databases {
				b.deployLive(t, s.Name)
			}
		}
	}
	for _, s := range tp.Services {
		if s.Kind != string(spec.KindWeb) {
			continue
		}
		healthy := func(code int) bool { return code >= 200 && code < 400 }
		if why, ok := healthRefusedWithoutToken[id]; ok {
			t.Logf("%s: %s", s.Name, why)
			healthy = func(code int) bool { return code == http.StatusUnauthorized }
		}
		routes := []struct {
			path string
			ok   func(int) bool
		}{{s.HealthPath, healthy}, {"/", func(code int) bool { return code < 500 }}}
		for _, r := range routes {
			path := r.path
			var code int
			var err error
			deadline := time.Now().Add(templateRouteTimeout)
			for code, _, err = throughAddress(s.Name, "GET", path, "", nil); (err != nil || !r.ok(code)) && time.Now().Before(deadline); code, _, err = throughAddress(s.Name, "GET", path, "", nil) {
				time.Sleep(2 * time.Second)
			}
			if err != nil || !r.ok(code) {
				t.Fatalf("%s%s through %s: %d %v\n%s", s.Name, path, sslipHost(s.Name), code, err, serviceLogs(s.Name))
			}
			t.Logf("%s%s answers %d", s.Name, path, code)
		}
	}
	if check := templateChecks[id]; check != nil {
		check(t, values)
	}
	for _, s := range tp.Services {
		sql := map[spec.Kind]string{spec.KindPostgres: appTablesSQL, spec.KindMySQL: appTablesMySQL, spec.KindMariaDB: appTablesMySQL}[spec.Kind(s.Kind)]
		if sql == "" {
			continue
		}
		if why, ok := databaseEmptyUntilFirstVisit[id]; ok {
			t.Logf("%s: tables not checked: %s", s.Name, why)
			continue
		}
		if n, _ := strconv.Atoi(databaseQuery(t, s, sql)); n == 0 {
			t.Fatalf("%s holds no tables: the app did not use it", s.Name)
		} else {
			t.Logf("%s holds %d tables", s.Name, n)
		}
	}
}

func TestE2ETemplates(t *testing.T) {
	ids := templateIDs()
	b := setup(t)
	if _, err := run(t, "", "recovery-key", "init"); err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		t.Run(id, func(t *testing.T) {
			if dl, ok := t.Deadline(); ok && time.Until(dl) < templateTimeReserve {
				t.Skipf("less than %s left before the test deadline", templateTimeReserve)
			}
			b.installTemplate(t, id)
		})
	}
}
