package imports

import (
	"errors"
	"slices"
	"testing"

	"github.com/behzodhalil/yawl/internal/compose"
	"github.com/behzodhalil/yawl/internal/spec"
)

const coolifyAppJSON = `{
  "uuid": "app1", "name": "Shop", "build_pack": "nixpacks",
  "git_repository": "acme/shop", "git_branch": "main",
  "fqdn": "https://shop.acme.uz,https://k8s0w.1.2.3.4.sslip.io",
  "ports_exposes": "3000", "base_directory": "/web", "dockerfile_location": "/Dockerfile",
  "start_command": "npm start", "pre_deployment_command": "npx prisma migrate deploy",
  "post_deployment_command": "curl https://hooks.acme.uz/done",
  "health_check_enabled": true, "health_check_type": "http", "health_check_path": "/healthz",
  "custom_docker_run_options": null, "limits_memory": "0"
}`

const coolifyEnvs = `[
  {"key": "NIXPACKS_NODE_VERSION", "value": "22", "real_value": "22", "is_preview": false, "is_runtime": false, "is_buildtime": true},
  {"key": "DATABASE_URL", "value": "postgres://u:p@pg1:5432/shop", "real_value": "postgres://u:p@pg1:5432/shop", "is_preview": false, "is_runtime": true, "is_buildtime": true},
  {"key": "DATABASE_URL", "value": "x", "real_value": "x", "is_preview": true, "is_runtime": true},
  {"key": "REDIS_URL", "value": "redis://default:p@kv1:6379/0", "real_value": "redis://default:p@kv1:6379/0", "is_preview": false, "is_runtime": true},
  {"key": "DB_HOST", "value": "pg1", "real_value": "pg1", "is_preview": false, "is_runtime": true},
  {"key": "APP_URL", "value": "{{project.URL}}", "real_value": "https://shop.acme.uz", "is_preview": false, "is_runtime": true},
  {"key": "NPM_TOKEN", "value": "t", "real_value": "t", "is_preview": false, "is_runtime": false, "is_buildtime": true},
  {"key": "STRIPE_KEY", "is_preview": false, "is_runtime": true, "is_shown_once": true},
  {"key": "SQLITE", "value": "file://lite1/db", "real_value": "file://lite1/db", "is_preview": false, "is_runtime": true}
]`

const coolifyStorages = `{
  "persistent_storages": [{"name": "app1-uploads", "mount_path": "/app/uploads", "host_path": null}],
  "file_storages": [{"mount_path": "/app/config.json"}]
}`

const coolifyTasks = `[
  {"name": "nightly", "enabled": true, "command": "npm run report", "frequency": "daily"},
  {"name": "sync", "enabled": true, "command": "npm run sync", "frequency": "*/5 * * * *"},
  {"name": "old", "enabled": false, "command": "x", "frequency": "hourly"}
]`

const coolifyDatabases = `[
  {"uuid": "pg1", "name": "Shop", "database_type": "standalone-postgresql", "image": "postgres:16-alpine"},
  {"uuid": "kv1", "name": "cache", "database_type": "standalone-dragonfly", "image": "docker.dragonflydb.io/dragonflydb/dragonfly"},
  {"uuid": "lite1", "name": "lite", "database_type": "standalone-sqlite"},
  {"uuid": "other", "name": "unused", "database_type": "standalone-mysql", "image": "mysql:8"}
]`

func TestCoolify(t *testing.T) {
	r, err := Coolify(CoolifyAPI{App: []byte(coolifyAppJSON), Envs: []byte(coolifyEnvs), Storages: []byte(coolifyStorages),
		Tasks: []byte(coolifyTasks), Databases: []byte(coolifyDatabases)}, "")
	if err != nil {
		t.Fatal(err)
	}
	by := byName(r)
	if a := by["shop"]; a.Kind != spec.KindWeb || a.Port != 3000 || a.Repo != "https://github.com/acme/shop" || a.Branch != "main" ||
		a.Root != "web" || a.HealthPath != "/healthz" || !slices.Equal(a.Domains, []string{"shop.acme.uz"}) ||
		!slices.Equal(a.Command, []string{"sh", "-c", "npm start"}) || !slices.Equal(a.Release, []string{"sh", "-c", "npx prisma migrate deploy"}) ||
		!slices.Equal(a.Volumes, []spec.Volume{{Name: "uploads", Path: "/app/uploads"}}) {
		t.Fatalf("app %+v", a)
	}
	if c := by["shop-nightly"]; c.Kind != spec.KindCron || c.Schedule != "0 0 * * *" || c.Root != "web" || c.Repo != "https://github.com/acme/shop" {
		t.Fatalf("cron %+v", c)
	}
	if by["shop-sync"].Schedule != "*/5 * * * *" || by["shop-old"].Name != "" {
		t.Fatalf("%+v", r.Services)
	}
	if d := by["shop-postgres"]; d.Kind != spec.KindPostgres || d.Version != 16 {
		t.Fatalf("db %+v", d)
	}
	if by["cache"].Kind != spec.KindValkey || by["unused"].Name != "" {
		t.Fatalf("%+v", r.Services)
	}
	for _, s := range []string{"shop", "shop-nightly"} {
		for k, want := range map[string]compose.Var{
			"DATABASE_URL": {Ref: "shop-postgres.url"},
			"REDIS_URL":    {Ref: "cache.url"},
			"APP_URL":      {Value: "https://shop.acme.uz"},
			"SQLITE":       {Value: "file://lite1/db"},
		} {
			want.Service, want.Key = s, k
			if got, _ := varOf(r, s, k); got != want {
				t.Errorf("%s %s = %+v", s, k, got)
			}
		}
	}
	for _, k := range []string{"DB_HOST", "NPM_TOKEN", "STRIPE_KEY", "NIXPACKS_NODE_VERSION"} {
		if v, ok := varOf(r, "shop", k); ok {
			t.Errorf("%s carried: %+v", k, v)
		}
	}
	hasNotes(t, r,
		"shop: k8s0w.1.2.3.4.sslip.io is Coolify's own address and is not carried; Yawl gives the service its own.",
		"shop: post_deployment_command is not carried; Yawl runs a release command before the new version starts, not after.",
		"shop: the file at /app/config.json is not carried; put it in the image or a volume.",
		"shop: volume uploads at /app/uploads starts empty; copy the data from Coolify's volume app1-uploads into it once it runs.",
		"shop: NIXPACKS_* variables are not carried; Yawl builds with its own builder or Railpack.",
		"shop-old: is turned off in Coolify and is not carried.",
		"shop: DB_HOST names shop-postgres's host and is not carried; Yawl gives shop-postgres.url, the whole address, so set DB_HOST from it with yawl env set.",
		"shop: NPM_TOKEN is for the build only; set it with yawl env set shop NPM_TOKEN --build.",
		"shop: STRIPE_KEY is shown once in Coolify and cannot be read; set it with yawl env set shop STRIPE_KEY.",
		"shop: database lite (standalone-sqlite) is not carried; Yawl does not run it, so the app keeps its address.",
		"cache: starts empty; Yawl does not import into Valkey, a cache.",
	)
}

func TestCoolifyImageAndSecrets(t *testing.T) {
	r, err := Coolify(CoolifyAPI{App: []byte(`{"name": "api", "build_pack": "dockerimage", "docker_registry_image_name": "ghcr.io/acme/api",
		"ports_exposes": "", "start_command": null}`), Envs: []byte(`[]`)}, "backend")
	if err != nil {
		t.Fatal(err)
	}
	if a := byName(r)["backend"]; a.Kind != spec.KindWorker || a.Image != "ghcr.io/acme/api:latest" || a.Repo != "" {
		t.Fatalf("%+v", r.Services)
	}
	hidden := []byte(`{"name": "api", "build_pack": "nixpacks", "ports_exposes": "80"}`)
	if _, err := Coolify(CoolifyAPI{App: hidden, Envs: []byte(`[]`)}, ""); !errors.Is(err, errCoolifySecrets) {
		t.Fatalf("%v", err)
	}
	shown := []byte(`{"name": "api", "build_pack": "nixpacks", "ports_exposes": "80", "start_command": null}`)
	if _, err := Coolify(CoolifyAPI{App: shown, Envs: []byte(`[{"key": "A", "is_runtime": true}]`)}, ""); !errors.Is(err, errCoolifySecrets) {
		t.Fatalf("%v", err)
	}
	r, _ = Coolify(CoolifyAPI{App: []byte(`{"name": "stack", "build_pack": "dockercompose", "start_command": null}`), Envs: []byte(`[]`)}, "")
	if len(r.Services) != 0 {
		t.Fatalf("%+v", r.Services)
	}
	hasNotes(t, r, "stack: is a compose app; import its compose file with yawl compose import, in its repository.")
}
