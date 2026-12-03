package imports

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/behzodhalil/yawl/internal/compose"
	"github.com/behzodhalil/yawl/internal/spec"
)

type DokployAPI struct {
	App, Schedules []byte
	Databases      []DokployDatabase
}

type DokployDatabase struct {
	Router string
	Body   []byte
}

var DokployRouters = map[string]spec.Kind{
	"postgres": spec.KindPostgres, "mysql": spec.KindMySQL, "mariadb": spec.KindMariaDB, "mongo": spec.KindMongoDB, "redis": spec.KindValkey,
}

type dokployApp struct {
	Name               string   `json:"name"`
	Env                string   `json:"env"`
	BuildArgs          string   `json:"buildArgs"`
	BuildType          string   `json:"buildType"`
	SourceType         string   `json:"sourceType"`
	Repository         string   `json:"repository"`
	Owner              string   `json:"owner"`
	Branch             string   `json:"branch"`
	BuildPath          string   `json:"buildPath"`
	CustomGitURL       string   `json:"customGitUrl"`
	CustomGitBranch    string   `json:"customGitBranch"`
	CustomGitBuildPath string   `json:"customGitBuildPath"`
	DockerImage        string   `json:"dockerImage"`
	Username           string   `json:"username"`
	Dockerfile         string   `json:"dockerfile"`
	Command            string   `json:"command"`
	Args               []string `json:"args"`
	Replicas           int      `json:"replicas"`
	Domains            []struct {
		Host string `json:"host"`
		Port int    `json:"port"`
		Path string `json:"path"`
	} `json:"domains"`
	Mounts []struct {
		Type       string `json:"type"`
		MountPath  string `json:"mountPath"`
		VolumeName string `json:"volumeName"`
		HostPath   string `json:"hostPath"`
	} `json:"mounts"`
	Ports []struct {
		PublishedPort int `json:"publishedPort"`
		TargetPort    int `json:"targetPort"`
	} `json:"ports"`
}

func Dokploy(in DokployAPI, name string) (compose.Result, error) {
	var a dokployApp
	if err := json.Unmarshal(in.App, &a); err != nil {
		return compose.Result{}, fmt.Errorf("Dokploy's application: %w", err)
	}
	name = cmp.Or(name, slug(a.Name))
	var r compose.Result
	app := spec.Service{Name: name, Kind: spec.KindWorker, Replicas: replicas(&r, name, a.Replicas)}
	switch a.SourceType {
	case "docker":
		app.Image = a.DockerImage
		if a.Username != "" {
			warn(&r, name, "the registry login is not carried; add it in Integrations, Registries.")
		}
	case "github":
		app.Repo, app.Branch = "https://github.com/"+a.Owner+"/"+a.Repository, a.Branch
		root(&r, &app, a.BuildPath)
	case "git":
		app.Repo, app.Branch = a.CustomGitURL, a.CustomGitBranch
		root(&r, &app, a.CustomGitBuildPath)
	default:
		warn(&r, name, "builds from %s; Yawl uses this folder's origin and current branch.", a.SourceType)
	}
	if df := strings.TrimPrefix(a.Dockerfile, "./"); a.BuildType == "dockerfile" && df != "" && df != "Dockerfile" {
		warn(&r, name, "builds %s; Yawl builds the Dockerfile at the root it builds.", a.Dockerfile)
	}
	if len(a.Args) > 0 {
		app.Command = append([]string{cmp.Or(a.Command, "sh")}, a.Args...)
	} else {
		app.Command = shell(a.Command)
	}
	var hosts []string
	for _, d := range a.Domains {
		switch {
		case strings.HasSuffix(d.Host, ".traefik.me"), strings.HasSuffix(d.Host, ".sslip.io"):
			warn(&r, name, "%s is Dokploy's own address and is not carried; Yawl gives the service its own.", d.Host)
		case d.Path != "" && d.Path != "/":
			warn(&r, name, "%s%s is not carried; Yawl serves a whole host.", d.Host, d.Path)
		default:
			hosts = append(hosts, d.Host)
		}
		if app.Port == 0 {
			app.Kind, app.Port = spec.KindWeb, cmp.Or(d.Port, 3000)
		}
	}
	app.Domains = domains(&r, name, hosts)
	for _, p := range a.Ports {
		warn(&r, name, "port %d published as %d is not carried; set outside_port in yawl.yaml if it must stay open.", p.TargetPort, p.PublishedPort)
	}
	for _, m := range a.Mounts {
		if m.Type == "file" {
			warn(&r, name, "the file at %s is not carried; put it in the image or a volume.", m.MountPath)
			continue
		}
		v := spec.Volume{Name: volumeName(cmp.Or(m.VolumeName, path.Base(m.MountPath))), Path: m.MountPath}
		app.Volumes = append(app.Volumes, v)
		emptyVolume(&r, name, v, cmp.Or(m.HostPath, "Dokploy's volume "+m.VolumeName))
	}
	if len(app.Volumes) > 0 && app.Replicas > 0 {
		warn(&r, name, "has a volume, so it runs one copy.")
		app.Replicas = 0
	}
	if strings.TrimSpace(a.BuildArgs) != "" {
		warn(&r, name, "build arguments are not carried; set each with yawl env set %s <KEY> --build.", name)
	}

	svcs := []spec.Service{app}
	if len(in.Schedules) > 0 {
		var ss []struct {
			Name           string `json:"name"`
			Enabled        bool   `json:"enabled"`
			CronExpression string `json:"cronExpression"`
			Command        string `json:"command"`
			ShellType      string `json:"shellType"`
			Timezone       string `json:"timezone"`
		}
		if err := json.Unmarshal(in.Schedules, &ss); err != nil {
			return compose.Result{}, fmt.Errorf("Dokploy's schedules: %w", err)
		}
		for _, s := range ss {
			n := name + "-" + slug(s.Name)
			if !s.Enabled {
				warn(&r, n, "is turned off in Dokploy and is not carried.")
				continue
			}
			svcs = append(svcs, spec.Service{Name: n, Kind: spec.KindCron, Repo: app.Repo, Branch: app.Branch, Image: app.Image, Root: app.Root,
				Schedule: s.CronExpression, Timezone: s.Timezone, Command: []string{cmp.Or(s.ShellType, "sh"), "-c", s.Command}})
		}
	}

	dbs := map[string]linkedDB{}
	for _, d := range in.Databases {
		var db struct{ Name, AppName, DockerImage string }
		if err := json.Unmarshal(d.Body, &db); err != nil {
			return compose.Result{}, fmt.Errorf("Dokploy's %s: %w", d.Router, err)
		}
		dbs[db.AppName] = linkedDB{name: db.Name, kind: DokployRouters[d.Router], image: db.DockerImage, platform: d.Router}
	}
	link := newLinker(&r, name, dbs)
	env, keys := dotenv(a.Env)
	for _, k := range keys {
		if strings.Contains(env[k], "${{") {
			warn(&r, name, "%s uses a Dokploy shared variable and is not carried; set it with yawl env set %s %s.", k, name, k)
			continue
		}
		for _, s := range svcs {
			link.add(s.Name, k, env[k])
		}
	}
	r.Services = append(svcs, r.Services...)
	return done(r)
}

func dotenv(s string) (map[string]string, []string) {
	env := map[string]string{}
	var keys []string
	for s != "" {
		var line string
		line, s, _ = strings.Cut(s, "\n")
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(strings.TrimPrefix(line, "export "), "=")
		if !ok || strings.HasPrefix(line, "#") {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if v != "" && strings.ContainsRune("\"'`", rune(v[0])) {
			q, body := v[:1], v[1:]
			for !strings.Contains(body, q) && s != "" {
				line, s, _ = strings.Cut(s, "\n")
				body += "\n" + line
			}
			v, _, _ = strings.Cut(body, q)
			if q == `"` {
				v = strings.ReplaceAll(v, `\n`, "\n")
			}
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		if _, seen := env[k]; !seen {
			keys = append(keys, k)
		}
		env[k] = v
	}
	return env, keys
}
