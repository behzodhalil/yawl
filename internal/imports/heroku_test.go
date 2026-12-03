package imports

import (
	"slices"
	"testing"

	"github.com/behzodhalil/yawl/internal/compose"
	"github.com/behzodhalil/yawl/internal/spec"
)

const herokuProcfile = `# processes
web: bundle exec puma -C config/puma.rb
worker: bundle exec sidekiq
release: bin/rails db:migrate
clock: bundle exec clockwork clock.rb
`

const herokuAppJSONFile = `{
  "name": "Shop",
  "description": "A shop",
  "env": {
    "RAILS_ENV": "production",
    "SECRET_KEY_BASE": {"generator": "secret"},
    "STRIPE_KEY": {"description": "from Stripe", "required": true},
    "OPTIONAL": {"required": false},
    "GREETING": {"value": "from app.json"}
  },
  "addons": ["heroku-postgresql:essential-0", {"plan": "heroku-redis:mini"}, "scheduler:standard", "papertrail"],
  "formation": {"web": {"quantity": 3, "size": "standard-1x"}, "clock": {"quantity": 0}},
  "scripts": {"postdeploy": {"command": "bin/rails db:seed", "size": "standard-1x"}},
  "buildpacks": [{"url": "heroku/ruby"}],
  "stack": "heroku-24"
}`

const herokuConfig = `{
  "DATABASE_URL": "postgres://u:p@ec2-1-2-3-4.compute-1.amazonaws.com:5432/d1",
  "GREETING": "it's here",
  "HEROKU_POSTGRESQL_PINK_URL": "postgres://u:p@ec2-1-2-3-4.compute-1.amazonaws.com:5432/d1",
  "HEROKU_POSTGRESQL_TEAL_URL": "postgres://u:p@c9.cluster-x.us-east-1.rds.amazonaws.com:5432/d2",
  "HEROKU_REDIS_MAROON_URL": "rediss://:p@ec2-9-9-9-9.compute-1.amazonaws.com:6380",
  "NEON_URL": "postgres://u:p@ep-1.neon.tech/d",
  "PRIVATE_KEY": "-----BEGIN KEY-----\nabc\n-----END KEY-----",
  "REDIS_URL": "rediss://:p@ec2-5-6-7-8.compute-1.amazonaws.com:6379"
}`

func TestHeroku(t *testing.T) {
	r, err := Heroku([]byte(herokuProcfile), []byte(herokuAppJSONFile), []byte(herokuConfig), "shop")
	if err != nil {
		t.Fatal(err)
	}
	by := byName(r)
	if w := by["shop"]; w.Kind != spec.KindWeb || w.Port != 8080 || w.Replicas != 3 || len(w.Command) != 0 ||
		!slices.Equal(w.Release, []string{"sh", "-c", "bin/rails db:migrate"}) {
		t.Fatalf("web %+v", w)
	}
	if w := by["shop-worker"]; w.Kind != spec.KindWorker || !slices.Equal(w.Command, []string{"sh", "-c", "bundle exec sidekiq"}) {
		t.Fatalf("worker %+v", w)
	}
	if _, ok := by["shop-release"]; ok {
		t.Fatal("release became a service")
	}
	for n, k := range map[string]spec.Kind{"shop-db": spec.KindPostgres, "shop-db-teal": spec.KindPostgres, "shop-redis": spec.KindValkey, "shop-redis-maroon": spec.KindValkey} {
		if by[n].Kind != k {
			t.Errorf("%s: %+v", n, by[n])
		}
	}
	if len(r.Services) != 7 {
		t.Fatalf("services %+v", r.Services)
	}
	for _, s := range []string{"shop", "shop-worker", "shop-clock"} {
		for k, want := range map[string]compose.Var{
			"DATABASE_URL":               {Ref: "shop-db.url"},
			"HEROKU_POSTGRESQL_PINK_URL": {Ref: "shop-db.url"},
			"HEROKU_POSTGRESQL_TEAL_URL": {Ref: "shop-db-teal.url"},
			"REDIS_URL":                  {Ref: "shop-redis.url"},
			"HEROKU_REDIS_MAROON_URL":    {Ref: "shop-redis-maroon.url"},
			"PRIVATE_KEY":                {Value: "-----BEGIN KEY-----\nabc\n-----END KEY-----"},
			"NEON_URL":                   {Value: "postgres://u:p@ep-1.neon.tech/d"},
			"GREETING":                   {Value: "it's here"},
			"RAILS_ENV":                  {Value: "production"},
		} {
			want.Service, want.Key = s, k
			if got, _ := varOf(r, s, k); got != want {
				t.Errorf("%s %s = %+v", s, k, got)
			}
		}
		if v, _ := varOf(r, s, "SECRET_KEY_BASE"); !v.GeneratedSecret || len(v.Value) != 32 {
			t.Errorf("%s secret %+v", s, v)
		}
	}
	a, _ := varOf(r, "shop", "SECRET_KEY_BASE")
	b, _ := varOf(r, "shop-worker", "SECRET_KEY_BASE")
	if a.Value != b.Value {
		t.Error("one generated secret differs between processes")
	}
	for _, k := range []string{"STRIPE_KEY", "OPTIONAL"} {
		if _, ok := varOf(r, "shop", k); ok {
			t.Errorf("%s was set", k)
		}
	}
	hasNotes(t, r,
		`shop-db: the data is not moved; run heroku pg:backups:capture DATABASE_URL -a shop, then yawl db import shop-db "$(heroku pg:backups:url -a shop)" once it runs.`,
		`shop-db-teal: the data is not moved; run heroku pg:backups:capture HEROKU_POSTGRESQL_TEAL_URL -a shop, then yawl db import shop-db-teal "$(heroku pg:backups:url -a shop)" once it runs.`,
		"shop-redis: starts empty; Yawl does not import into Valkey, a cache.",
		"shop: REDIS_URL is rediss:// on Heroku; shop-redis.url is plain redis:// on the server's own network, so drop the app's TLS options for it.",
		"shop: STRIPE_KEY has no value in app.json; set it with yawl env set shop STRIPE_KEY.",
		"shop: add-on papertrail is not carried; set its variables with yawl env set, or run it as a service.",
		"shop: scripts.postdeploy is not carried; Heroku ran it once when the app was made, so run it once by hand after the first deploy.",
		"shop: buildpacks is not carried; Yawl's builder or Railpack decides how to build.",
		"shop-clock: is scaled to 0 on Heroku; Yawl runs one copy, so stop it with yawl stop shop-clock if it should stay off.",
	)
}

func TestHerokuWithoutConfig(t *testing.T) {
	r, err := Heroku([]byte("web: node server.js\n"), []byte(`{"addons": ["heroku-postgresql"]}`), nil, "api")
	if err != nil {
		t.Fatal(err)
	}
	if by := byName(r); by["api"].Kind != spec.KindWeb || by["api-db"].Kind != spec.KindPostgres {
		t.Fatalf("%+v", r.Services)
	}
	if v, _ := varOf(r, "api", "DATABASE_URL"); v.Ref != "api-db.url" {
		t.Fatalf("%+v", r.Vars)
	}
	hasNotes(t, r, "api: config vars are kept on Heroku; save them with heroku config --json -a api > heroku.json and pass --config heroku.json.")

	if _, err := Heroku([]byte("this is not a procfile\n"), nil, nil, "x"); err == nil {
		t.Fatal("a bad Procfile was read")
	}
	if _, err := Heroku([]byte("\n# nothing\n"), nil, nil, "x"); err == nil {
		t.Fatal("an empty Procfile was read")
	}
}
