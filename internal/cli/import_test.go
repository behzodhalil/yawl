package cli

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const shopRender = `services:
  - type: web
    name: app
    runtime: node
    buildCommand: npm ci
    startCommand: node server.js
    preDeployCommand: npm run migrate
    healthCheckPath: /healthz
    domains: [shop.acme.uz]
    envVars:
      - {key: DATABASE_URL, fromDatabase: {name: db, property: connectionString}}
      - {key: SESSION_SECRET, generateValue: true}
      - {key: STRIPE_KEY, sync: false}
      - {key: NODE_ENV, value: production}
  - type: cron
    name: nightly
    runtime: node
    schedule: "0 3 * * *"
    startCommand: node jobs/nightly.js
databases:
  - {name: db, postgresMajorVersion: "16"}
`

func TestImportRenderWrites(t *testing.T) {
	a := composeServer(t)
	dir := composeRepo(t, "")
	os.WriteFile(filepath.Join(dir, "render.yaml"), []byte(shopRender), 0o644)
	out := &bytes.Buffer{}
	stdout = out
	if err := Run(context.Background(), "import", []string{"render", "--server", "hel1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "yawl.yaml"))
	y := string(b)
	for _, want := range []string{"project: shop\n", "name: app", "kind: web", "repo: https://github.com/acme/shop.git", "port: 10000",
		"health_path: /healthz", "release: [sh, -c, npm run migrate]", "domains: [shop.acme.uz]", "command: [sh, -c, node server.js]",
		"name: nightly", "kind: cron", "schedule: 0 3 * * *", "timezone: UTC", "name: db", "kind: postgres", "version: 16"} {
		if !strings.Contains(y, want) {
			t.Errorf("yawl.yaml lacks %q:\n%s", want, y)
		}
	}
	for _, want := range []string{"Added app (web).", "Added nightly (cron).", "Added db (postgres).",
		"Note: app: buildCommand is not carried; Yawl's builder or Railpack decides how to build.",
		"Note: app: STRIPE_KEY is kept on Render; set it with yawl env set app STRIPE_KEY.",
		"Note: app SESSION_SECRET is generated only with --apply; or set your own with yawl env set.",
		"yawl env set app DATABASE_URL --ref db.url", "yawl env set app NODE_ENV"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if a.applied != "" || a.everything.Len() != 0 {
		t.Fatalf("something was sent: %q", a.everything.String())
	}
	if err := Run(context.Background(), "import", []string{"render"}); err != nil {
		t.Fatal(err)
	}
	again, _ := os.ReadFile(filepath.Join(dir, "yawl.yaml"))
	os.WriteFile(filepath.Join(dir, "yawl.yaml"), []byte(strings.Replace(string(again), "version: 16", "version: 17", 1)), 0o644)
	if err := Run(context.Background(), "import", []string{"render"}); err == nil || err.Error() != "db is already in yawl.yaml; rename it in render.yaml first" {
		t.Fatalf("%v", err)
	}
}

func TestImportDokku(t *testing.T) {
	composeServer(t)
	dir := composeRepo(t, "")
	if err := Run(context.Background(), "import", []string{"dokku"}); err == nil || !strings.HasPrefix(err.Error(), "usage: yawl import dokku") {
		t.Fatalf("%v", err)
	}
	os.WriteFile(filepath.Join(dir, "dokku.env"), []byte("export DATABASE_URL='postgres://postgres:pw@dokku-postgres-shopdb:5432/shopdb'\nexport DOKKU_APP_TYPE='herokuish'\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "storage.txt"), []byte("-----> web volume bind-mounts:\n       /var/lib/dokku/data/storage/web:/app/storage\n"), 0o644)
	out := &bytes.Buffer{}
	stdout = out
	if err := Run(context.Background(), "import", []string{"dokku", "dokku.env", "--storage", "storage.txt", "--name", "web", "--server", "hel1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "yawl.yaml"))
	for _, want := range []string{"name: web", "port: 5000", "path: /app/storage", "name: shopdb", "kind: postgres"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("yawl.yaml lacks %q:\n%s", want, b)
		}
	}
	if !strings.Contains(out.String(), "yawl env set web DATABASE_URL --ref shopdb.url") || strings.Contains(out.String(), "DOKKU_APP_TYPE") {
		t.Fatalf("%s", out)
	}
	if err := Run(context.Background(), "import", []string{"railway"}); err == nil || !strings.HasPrefix(err.Error(), "usage: yawl import render|fly") {
		t.Fatalf("%v", err)
	}
}

func TestImportHeroku(t *testing.T) {
	composeServer(t)
	dir := composeRepo(t, "")
	if err := Run(context.Background(), "import", []string{"heroku"}); err == nil || !os.IsNotExist(err) {
		t.Fatalf("%v", err)
	}
	os.WriteFile(filepath.Join(dir, "Procfile"), []byte("web: node server.js\nrelease: npm run migrate\nworker: node worker.js\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "app.json"), []byte(`{"formation": {"web": {"quantity": 2}}}`), 0o644)
	os.WriteFile(filepath.Join(dir, "heroku.json"), []byte(`{"DATABASE_URL": "postgres://u:p@ec2-1.compute-1.amazonaws.com:5432/d", "NODE_ENV": "production"}`), 0o644)
	out := &bytes.Buffer{}
	stdout = out
	if err := Run(context.Background(), "import", []string{"heroku", "--config", "heroku.json", "--name", "shop", "--server", "hel1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "yawl.yaml"))
	for _, want := range []string{"name: shop\n", "port: 8080", "replicas: 2", "release: [sh, -c, npm run migrate]", "name: shop-worker",
		"command: [sh, -c, node worker.js]", "name: shop-db", "kind: postgres"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("yawl.yaml lacks %q:\n%s", want, b)
		}
	}
	for _, want := range []string{"yawl env set shop DATABASE_URL --ref shop-db.url", "yawl env set shop-worker NODE_ENV",
		`yawl db import shop-db "$(heroku pg:backups:url -a shop)"`} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestImportCoolify(t *testing.T) {
	composeServer(t)
	dir := composeRepo(t, "")
	routes := map[string]string{
		"/api/v1/applications/app1": `{"name": "Shop", "build_pack": "dockerfile", "git_repository": "acme/shop", "git_branch": "prod",
			"base_directory": "/web", "ports_exposes": "3000", "fqdn": "https://shop.acme.uz", "start_command": null, "pre_deployment_command": null}`,
		"/api/v1/applications/app1/envs": `[{"key": "DATABASE_URL", "value": "postgres://u:p@pg1:5432/shop", "real_value": "postgres://u:p@pg1:5432/shop", "is_runtime": true}]`,
		"/api/v1/databases":              `[{"uuid": "pg1", "name": "shop-db", "database_type": "standalone-postgresql", "image": "postgres:17"}]`,
	}
	cool := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		body, ok := routes[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	defer cool.Close()
	if err := Run(context.Background(), "import", []string{"coolify", "app1"}); err == nil || !strings.HasPrefix(err.Error(), "usage: yawl import coolify") {
		t.Fatalf("%v", err)
	}
	t.Setenv("COOLIFY_TOKEN", "wrong")
	if err := Run(context.Background(), "import", []string{"coolify", "app1", "--url", cool.URL}); err == nil || !strings.Contains(err.Error(), "refused the token") {
		t.Fatalf("%v", err)
	}
	t.Setenv("COOLIFY_TOKEN", "tok-1")
	out := &bytes.Buffer{}
	stdout = out
	if err := Run(context.Background(), "import", []string{"coolify", "app1", "--url", cool.URL + "/", "--server", "hel1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "yawl.yaml"))
	for _, want := range []string{"name: shop\n", "repo: https://github.com/acme/shop\n", "branch: prod", "root: web", "watch: [web/**]", "port: 3000", "domains: [shop.acme.uz]",
		"name: shop-db", "kind: postgres", "version: 17"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("yawl.yaml lacks %q:\n%s", want, b)
		}
	}
	if !strings.Contains(out.String(), "yawl env set shop DATABASE_URL --ref shop-db.url") {
		t.Fatalf("%s", out)
	}
}

func TestImportDokploy(t *testing.T) {
	composeServer(t)
	dir := composeRepo(t, "")
	routes := map[string]string{
		"/api/application.one?applicationId=a1": `{"name": "api", "environmentId": "e1", "sourceType": "git", "customGitUrl": "https://bot:glpat-secret1@git.acme.uz/acme/api.git",
			"customGitBranch": "main", "domains": [{"host": "api.acme.uz", "port": 8080}], "env": "DATABASE_URL=postgres://u:p@api-db-1:5432/api\nLOG=debug"}`,
		"/api/project.all": `[{"projectId": "p1", "environments": [{"environmentId": "e0", "postgres": [{"postgresId": "other"}]},
			{"environmentId": "e1", "postgres": [{"postgresId": "pg1", "name": "api-db"}], "redis": []}]}]`,
		"/api/postgres.one?postgresId=pg1": `{"name": "api-db", "appName": "api-db-1", "dockerImage": "postgres:16"}`,
	}
	dok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Header.Get("x-api-key") {
		case "key-1":
		case "limited":
			w.WriteHeader(http.StatusTooManyRequests)
			return
		default:
			w.WriteHeader(http.StatusForbidden)
			return
		}
		body, ok := routes[r.URL.RequestURI()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write([]byte(body))
	}))
	defer dok.Close()
	t.Setenv("DOKPLOY_TOKEN", "limited")
	if err := Run(context.Background(), "import", []string{"dokploy", "a1", "--url", dok.URL}); err == nil || !strings.Contains(err.Error(), "rate limit turned off") {
		t.Fatalf("%v", err)
	}
	t.Setenv("DOKPLOY_TOKEN", "key-1")
	out := &bytes.Buffer{}
	stdout = out
	if err := Run(context.Background(), "import", []string{"dokploy", "a1", "--url", dok.URL, "--server", "hel1"}); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(dir, "yawl.yaml"))
	if strings.Contains(string(b), "glpat-secret1") || strings.Contains(out.String(), "glpat-secret1") {
		t.Fatalf("the repository's login was written:\n%s", b)
	}
	for _, want := range []string{"name: api\n", "repo: https://git.acme.uz/acme/api.git", "port: 8080", "domains: [api.acme.uz]", "name: api-db", "version: 16"} {
		if !strings.Contains(string(b), want) {
			t.Errorf("yawl.yaml lacks %q:\n%s", want, b)
		}
	}
	for _, want := range []string{"yawl env set api DATABASE_URL --ref api-db.url", "yawl env set api LOG"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}
