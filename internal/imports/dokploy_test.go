package imports

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/behzodhalil/yawl/internal/compose"
	"github.com/behzodhalil/yawl/internal/spec"
)

const dokployEnv = "DATABASE_URL=postgresql://shop:pw@shop-db-x1y2z3:5432/shop\n" +
	"# a comment\n" +
	"GREETING=hello world # said once\n" +
	"QUOTED=\"two\\nlines\"\n" +
	"PRIVATE_KEY='-----BEGIN KEY-----\nabc\n-----END KEY-----'\n" +
	"export NODE_ENV=production\n" +
	"SHARED=${{project.SHARED}}\n" +
	"REDIS_URL=redis://default:pw@cache-a1b2c3:6379\n" +
	"MONGO_HOST=catalog-q9w8e7\n"

const dokployAppJSON = `{
  "name": "Shop Web", "appName": "shop-web-k3j2h1", "buildType": "nixpacks", "sourceType": "github",
  "owner": "acme", "repository": "shop", "branch": "main", "buildPath": "/apps/web",
  "command": "npm start", "args": [], "replicas": 2, "buildArgs": "NPM_TOKEN=x",
  "domains": [{"host": "shop.acme.uz", "port": 3000, "https": true, "path": "/"}, {"host": "shop-web-k3j2h1.1-2-3-4.traefik.me", "port": 3000, "path": "/"}, {"host": "shop-web-k3j2h1-8afeb9-1-2-3-4.sslip.io", "port": 3000, "path": "/"}],
  "mounts": [{"type": "volume", "mountPath": "/app/uploads", "volumeName": "shop-uploads"}, {"type": "file", "mountPath": "/app/.npmrc", "content": "x"}],
  "ports": [{"publishedPort": 9000, "targetPort": 9000, "protocol": "tcp"}],
  "env": ENV
}`

func TestDokploy(t *testing.T) {
	env, _ := json.Marshal(dokployEnv)
	app := []byte(strings.Replace(dokployAppJSON, "ENV", string(env), 1))
	r, err := Dokploy(DokployAPI{
		App:       app,
		Schedules: []byte(`[{"name": "Nightly report", "enabled": true, "cronExpression": "0 3 * * *", "command": "npm run report", "shellType": "bash", "timezone": "Asia/Tashkent"}, {"name": "off", "enabled": false}]`),
		Databases: []DokployDatabase{
			{Router: "postgres", Body: []byte(`{"name": "Shop DB", "appName": "shop-db-x1y2z3", "dockerImage": "postgres:18"}`)},
			{Router: "redis", Body: []byte(`{"name": "cache", "appName": "cache-a1b2c3", "dockerImage": "redis:7"}`)},
			{Router: "mongo", Body: []byte(`{"name": "catalog", "appName": "catalog-q9w8e7", "dockerImage": "mongo:7"}`)},
			{Router: "mysql", Body: []byte(`{"name": "unused", "appName": "unused-1", "dockerImage": "mysql:8"}`)},
		},
	}, "")
	if err != nil {
		t.Fatal(err)
	}
	by := byName(r)
	if a := by["shop-web"]; a.Kind != spec.KindWeb || a.Port != 3000 || a.Repo != "https://github.com/acme/shop" || a.Branch != "main" ||
		a.Root != "apps/web" || a.Replicas != 0 || !slices.Equal(a.Domains, []string{"shop.acme.uz"}) ||
		!slices.Equal(a.Command, []string{"sh", "-c", "npm start"}) ||
		!slices.Equal(a.Volumes, []spec.Volume{{Name: "shop-uploads", Path: "/app/uploads"}}) {
		t.Fatalf("app %+v", a)
	}
	if c := by["shop-web-nightly-report"]; c.Kind != spec.KindCron || c.Schedule != "0 3 * * *" || c.Timezone != "Asia/Tashkent" ||
		!slices.Equal(c.Command, []string{"bash", "-c", "npm run report"}) || c.Repo != "https://github.com/acme/shop" {
		t.Fatalf("cron %+v", c)
	}
	if d := by["shop-db"]; d.Kind != spec.KindPostgres || d.Version != 18 {
		t.Fatalf("db %+v", d)
	}
	if by["cache"].Kind != spec.KindValkey || by["catalog"].Kind != spec.KindMongoDB || by["unused"].Name != "" || by["shop-web-off"].Name != "" {
		t.Fatalf("%+v", r.Services)
	}
	for k, want := range map[string]compose.Var{
		"DATABASE_URL": {Ref: "shop-db.url"},
		"REDIS_URL":    {Ref: "cache.url"},
		"GREETING":     {Value: "hello world"},
		"QUOTED":       {Value: "two\nlines"},
		"PRIVATE_KEY":  {Value: "-----BEGIN KEY-----\nabc\n-----END KEY-----"},
		"NODE_ENV":     {Value: "production"},
	} {
		want.Service, want.Key = "shop-web", k
		if got, _ := varOf(r, "shop-web", k); got != want {
			t.Errorf("%s = %+v", k, got)
		}
	}
	for _, k := range []string{"SHARED", "MONGO_HOST"} {
		if v, ok := varOf(r, "shop-web", k); ok {
			t.Errorf("%s carried: %+v", k, v)
		}
	}
	if v, _ := varOf(r, "shop-web-nightly-report", "DATABASE_URL"); v.Ref != "shop-db.url" {
		t.Errorf("cron %+v", v)
	}
	hasNotes(t, r,
		"shop-web: shop-web-k3j2h1.1-2-3-4.traefik.me is Dokploy's own address and is not carried; Yawl gives the service its own.",
		"shop-web: port 9000 published as 9000 is not carried; set outside_port in yawl.yaml if it must stay open.",
		"shop-web: the file at /app/.npmrc is not carried; put it in the image or a volume.",
		"shop-web: build arguments are not carried; set each with yawl env set shop-web <KEY> --build.",
		"shop-web: SHARED uses a Dokploy shared variable and is not carried; set it with yawl env set shop-web SHARED.",
		"shop-web: MONGO_HOST names catalog's host and is not carried; Yawl gives catalog.url, the whole address, so set MONGO_HOST from it with yawl env set.",
		"shop-web-off: is turned off in Dokploy and is not carried.",
		"shop-web: has a volume, so it runs one copy.",
		"shop-web: shop-web-k3j2h1-8afeb9-1-2-3-4.sslip.io is Dokploy's own address and is not carried; Yawl gives the service its own.",
		"shop-web: volume shop-uploads at /app/uploads starts empty; copy the data from Dokploy's volume shop-uploads into it once it runs.",
	)
}

func TestDokployImage(t *testing.T) {
	r, err := Dokploy(DokployAPI{App: []byte(`{"name": "api", "sourceType": "docker", "dockerImage": "ghcr.io/acme/api:2", "username": "bot",
		"command": "/bin/api", "args": ["--port", "8080"], "replicas": 1}`)}, "backend")
	if err != nil {
		t.Fatal(err)
	}
	if a := byName(r)["backend"]; a.Kind != spec.KindWorker || a.Image != "ghcr.io/acme/api:2" || a.Replicas != 0 ||
		!slices.Equal(a.Command, []string{"/bin/api", "--port", "8080"}) {
		t.Fatalf("%+v", r.Services)
	}
	hasNotes(t, r, "backend: the registry login is not carried; add it in Integrations, Registries.")
	r, _ = Dokploy(DokployAPI{App: []byte(`{"name": "x", "sourceType": "gitlab"}`)}, "")
	hasNotes(t, r, "x: builds from gitlab; Yawl uses this folder's origin and current branch.")
}
