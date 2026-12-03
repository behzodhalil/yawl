package imports

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"github.com/behzodhalil/yawl/internal/compose"
	"github.com/behzodhalil/yawl/internal/spec"
)

type herokuEnv struct {
	Value     string `json:"value"`
	Generator string `json:"generator"`
	Required  *bool  `json:"required"`
}

func (e *herokuEnv) UnmarshalJSON(b []byte) error {
	if json.Unmarshal(b, &e.Value) == nil {
		return nil
	}
	type plain herokuEnv
	return json.Unmarshal(b, (*plain)(e))
}

type herokuAppJSON struct {
	Env       map[string]herokuEnv `json:"env"`
	Addons    []json.RawMessage    `json:"addons"`
	Formation map[string]struct {
		Quantity *int `json:"quantity"`
	} `json:"formation"`
	Scripts map[string]json.RawMessage `json:"scripts"`
}

var herokuAppRead = set("name", "description", "keywords", "logo", "repository", "website", "success_url",
	"env", "addons", "formation", "scripts")

var herokuAppWhy = map[string]string{
	"buildpacks":   "Yawl's builder or Railpack decides how to build.",
	"stack":        "Yawl's builder or Railpack decides how to build.",
	"image":        "Yawl's builder or Railpack decides how to build.",
	"environments": "review apps and Heroku CI are Heroku's; Yawl's previews use the web service's settings.",
}

var (
	procfileLine   = regexp.MustCompile(`^([A-Za-z0-9_-]+):\s*(.*)$`)
	herokuPostgres = regexp.MustCompile(`^(?:DATABASE_URL|HEROKU_POSTGRESQL_([A-Z0-9]+)_URL)$`)
	herokuKeyValue = regexp.MustCompile(`^(?:REDIS_URL|REDIS_TLS_URL|HEROKU_REDIS_([A-Z0-9]+)_URL)$`)
)

const herokuDataDomain = ".amazonaws.com"

func Heroku(procfile, appJSON, config []byte, name string) (compose.Result, error) {
	var r compose.Result
	procs, order, err := procfileOf(procfile)
	if err != nil {
		return compose.Result{}, err
	}
	var app herokuAppJSON
	var raw map[string]json.RawMessage
	if len(appJSON) > 0 {
		if err := json.Unmarshal(appJSON, &app); err != nil {
			return compose.Result{}, fmt.Errorf("not an app.json: %w", err)
		}
		json.Unmarshal(appJSON, &raw)
	}
	env := map[string]string{}
	if len(config) > 0 {
		if err := json.Unmarshal(config, &env); err != nil {
			return compose.Result{}, fmt.Errorf("not heroku config --json's output: %w", err)
		}
	}
	if len(order) == 0 {
		return compose.Result{}, errors.New("the Procfile has no process; add web: <command>")
	}

	var names []string
	for _, p := range order {
		s := spec.Service{Name: name + "-" + p, Kind: spec.KindWorker, Command: shell(procs[p])}
		switch p {
		case "release":
			continue
		case "web":
			s = spec.Service{Name: name, Kind: spec.KindWeb, Port: 8080, Release: shell(procs["release"])}
		}
		if f, ok := app.Formation[p]; ok && f.Quantity != nil {
			if *f.Quantity == 0 {
				warn(&r, s.Name, "is scaled to 0 on Heroku; Yawl runs one copy, so stop it with yawl stop %s if it should stay off.", s.Name)
			}
			s.Replicas = replicas(&r, s.Name, *f.Quantity)
		}
		r.Services = append(r.Services, s)
		names = append(names, s.Name)
	}
	if _, ok := procs["web"]; !ok && procs["release"] != "" {
		warn(&r, name, "release: is not carried; Yawl runs a release command on a web service, and the Procfile has no web:.")
	}

	dbs := map[string]string{}
	byKind := map[spec.Kind]string{}
	dataHost := func(k, v string) (spec.Kind, string, string) {
		u, err := url.Parse(v)
		if err != nil || !strings.HasSuffix(u.Hostname(), herokuDataDomain) {
			return "", "", ""
		}
		if m := herokuPostgres.FindStringSubmatch(k); m != nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
			return spec.KindPostgres, u.Host + u.Path, m[1]
		}
		if m := herokuKeyValue.FindStringSubmatch(k); m != nil && (u.Scheme == "redis" || u.Scheme == "rediss") {
			return spec.KindValkey, u.Hostname(), m[1]
		}
		return "", "", ""
	}
	newDB := func(kind spec.Kind, attachment string) string {
		n := name + "-db"
		if kind == spec.KindValkey {
			n = name + "-redis"
		}
		if attachment != "" {
			n += "-" + strings.ToLower(attachment)
		}
		byKind[kind] = n
		database(&r, n, kind, 0)
		if kind == spec.KindPostgres {
			from := "DATABASE_URL"
			if attachment != "" {
				from = "HEROKU_POSTGRESQL_" + attachment + "_URL"
			}
			r.Warnings[len(r.Warnings)-1] = fmt.Sprintf("%s: the data is not moved; run heroku pg:backups:capture %s -a %s, then yawl db import %s \"$(heroku pg:backups:url -a %s)\" once it runs.", n, from, name, n, name)
		}
		return n
	}
	for _, k := range keysOf(env) {
		if kind, id, attachment := dataHost(k, env[k]); kind != "" {
			if dbs[id] == "" {
				dbs[id] = newDB(kind, attachment)
			}
			if strings.HasPrefix(env[k], "rediss:") {
				warn(&r, name, "%s is rediss:// on Heroku; %s.url is plain redis:// on the server's own network, so drop the app's TLS options for it.", k, dbs[id])
			}
			for _, s := range names {
				add(&r, compose.Var{Service: s, Key: k, Ref: dbs[id] + ".url"}, nil)
			}
			continue
		}
		for _, s := range names {
			add(&r, compose.Var{Service: s, Key: k, Value: env[k]}, nil)
		}
	}

	for _, a := range app.Addons {
		plan := ""
		if json.Unmarshal(a, &plan) != nil {
			var o struct{ Plan string }
			json.Unmarshal(a, &o)
			plan = o.Plan
		}
		service, _, _ := strings.Cut(plan, ":")
		switch service {
		case "heroku-postgresql", "heroku-redis":
			kind, key := spec.KindPostgres, "DATABASE_URL"
			if service == "heroku-redis" {
				kind, key = spec.KindValkey, "REDIS_URL"
			}
			if byKind[kind] != "" {
				continue
			}
			db := newDB(kind, "")
			if _, set := env[key]; !set {
				for _, s := range names {
					add(&r, compose.Var{Service: s, Key: key, Ref: db + ".url"}, nil)
				}
			}
		case "scheduler":
			warn(&r, name, "Heroku Scheduler's jobs are not in app.json; add each as a cron service with its schedule and command (heroku addons:open scheduler -a %s lists them).", name)
		case "":
		default:
			warn(&r, name, "add-on %s is not carried; set its variables with yawl env set, or run it as a service.", plan)
		}
	}

	for _, k := range keysOf(app.Env) {
		if _, set := env[k]; set {
			continue
		}
		e := app.Env[k]
		switch {
		case e.Generator == "secret":
			secret := compose.Secret()
			for _, s := range names {
				add(&r, compose.Var{Service: s, Key: k, Value: secret, GeneratedSecret: true}, nil)
			}
		case e.Value != "":
			for _, s := range names {
				add(&r, compose.Var{Service: s, Key: k, Value: e.Value}, nil)
			}
		case e.Required == nil || *e.Required:
			warn(&r, name, "%s has no value in app.json; set it with yawl env set %s %s.", k, name, k)
		}
	}
	if len(config) == 0 {
		warn(&r, name, "config vars are kept on Heroku; save them with heroku config --json -a %s > heroku.json and pass --config heroku.json.", name)
	}
	for _, k := range keysOf(app.Scripts) {
		if k == "postdeploy" {
			warn(&r, name, "scripts.postdeploy is not carried; Heroku ran it once when the app was made, so run it once by hand after the first deploy.")
		} else {
			warn(&r, name, "scripts.%s is not carried; Yawl does not run it.", k)
		}
	}
	notCarried(&r, name, keysOf(raw), herokuAppRead, herokuAppWhy)
	return done(r)
}

func procfileOf(b []byte) (map[string]string, []string, error) {
	procs := map[string]string{}
	var order []string
	for _, l := range strings.Split(string(b), "\n") {
		l = strings.TrimSpace(l)
		if l == "" || strings.HasPrefix(l, "#") {
			continue
		}
		m := procfileLine.FindStringSubmatch(l)
		if m == nil {
			return nil, nil, fmt.Errorf("Procfile: %q is not <type>: <command>", l)
		}
		if _, ok := procs[m[1]]; !ok {
			order = append(order, m[1])
		}
		procs[m[1]] = m[2]
	}
	return procs, order, nil
}
