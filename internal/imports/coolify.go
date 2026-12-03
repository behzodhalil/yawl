package imports

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/behzodhalil/yawl/internal/compose"
	"github.com/behzodhalil/yawl/internal/spec"
)

type CoolifyAPI struct {
	App, Envs, Storages, Tasks, Databases []byte
}

type coolifyApp struct {
	UUID                    string  `json:"uuid"`
	Name                    string  `json:"name"`
	BuildPack               string  `json:"build_pack"`
	GitRepository           string  `json:"git_repository"`
	GitBranch               string  `json:"git_branch"`
	ImageName               string  `json:"docker_registry_image_name"`
	ImageTag                string  `json:"docker_registry_image_tag"`
	FQDN                    *string `json:"fqdn"`
	PortsExposes            string  `json:"ports_exposes"`
	BaseDirectory           string  `json:"base_directory"`
	DockerfileLocation      string  `json:"dockerfile_location"`
	StartCommand            *string `json:"start_command"`
	PreDeploymentCommand    *string `json:"pre_deployment_command"`
	PostDeploymentCommand   *string `json:"post_deployment_command"`
	HealthCheckEnabled      bool    `json:"health_check_enabled"`
	HealthCheckType         string  `json:"health_check_type"`
	HealthCheckPath         string  `json:"health_check_path"`
	CustomDockerRunOptions  *string `json:"custom_docker_run_options"`
	PreDeploymentContainer  *string `json:"pre_deployment_command_container"`
	PostDeploymentContainer *string `json:"post_deployment_command_container"`
}

type coolifyEnv struct {
	Key         string  `json:"key"`
	Value       *string `json:"value"`
	RealValue   *string `json:"real_value"`
	IsPreview   bool    `json:"is_preview"`
	IsRuntime   *bool   `json:"is_runtime"`
	IsBuildtime bool    `json:"is_buildtime"`
	IsShownOnce bool    `json:"is_shown_once"`
}

var coolifyKinds = map[string]spec.Kind{
	"standalone-postgresql": spec.KindPostgres, "standalone-mysql": spec.KindMySQL, "standalone-mariadb": spec.KindMariaDB,
	"standalone-mongodb": spec.KindMongoDB, "standalone-redis": spec.KindValkey, "standalone-keydb": spec.KindValkey,
	"standalone-dragonfly": spec.KindValkey, "standalone-clickhouse": spec.KindClickHouse,
}

var errCoolifySecrets = errors.New("Coolify hid the secrets from this token; make one with the read:sensitive (or root) permission in Keys & Tokens")

func Coolify(in CoolifyAPI, name string) (compose.Result, error) {
	var a coolifyApp
	if err := json.Unmarshal(in.App, &a); err != nil {
		return compose.Result{}, fmt.Errorf("Coolify's application: %w", err)
	}
	var envs []coolifyEnv
	var rawEnvs []map[string]json.RawMessage
	if err := json.Unmarshal(in.Envs, &envs); err != nil {
		return compose.Result{}, fmt.Errorf("Coolify's variables: %w", err)
	}
	json.Unmarshal(in.Envs, &rawEnvs)
	var raw map[string]json.RawMessage
	json.Unmarshal(in.App, &raw)
	if _, shown := raw["start_command"]; !shown {
		return compose.Result{}, errCoolifySecrets
	}
	name = cmp.Or(name, slug(a.Name))
	var r compose.Result
	if a.BuildPack == "dockercompose" {
		warn(&r, name, "is a compose app; import its compose file with yawl compose import, in its repository.")
		return r, nil
	}

	app := spec.Service{Name: name, Kind: spec.KindWorker, Command: shell(deref(a.StartCommand)), Release: shell(deref(a.PreDeploymentCommand))}
	if a.BuildPack == "dockerimage" {
		app.Image = a.ImageName + ":" + cmp.Or(a.ImageTag, "latest")
	} else {
		app.Repo, app.Branch = coolifyRepo(a.GitRepository), a.GitBranch
		if app.Repo == "" && a.GitRepository != "" {
			warn(&r, name, "git repository %s is not a link Yawl can clone; Yawl uses this folder's origin.", a.GitRepository)
		}
		root(&r, &app, a.BaseDirectory)
		if l := strings.TrimPrefix(a.DockerfileLocation, "/"); a.BuildPack == "dockerfile" && l != "" && l != "Dockerfile" {
			warn(&r, name, "builds %s; Yawl builds the Dockerfile at the root it builds.", a.DockerfileLocation)
		}
	}
	if p, _, _ := strings.Cut(a.PortsExposes, ","); p != "" {
		port, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return compose.Result{}, fmt.Errorf("ports_exposes %q is not a port", a.PortsExposes)
		}
		app.Kind, app.Port = spec.KindWeb, port
		if strings.Contains(a.PortsExposes, ",") {
			warn(&r, name, "exposes %s; Yawl serves the first port only.", a.PortsExposes)
		}
		var hosts []string
		for _, f := range strings.Split(deref(a.FQDN), ",") {
			u, err := url.Parse(strings.TrimSpace(f))
			if err != nil || u.Hostname() == "" {
				continue
			}
			if h := u.Hostname(); strings.HasSuffix(h, ".sslip.io") || strings.HasSuffix(h, ".nip.io") {
				warn(&r, name, "%s is Coolify's own address and is not carried; Yawl gives the service its own.", h)
			} else {
				hosts = append(hosts, h)
			}
		}
		app.Domains = domains(&r, name, hosts)
		if a.HealthCheckEnabled && a.HealthCheckType != "cmd" {
			app.HealthPath = a.HealthCheckPath
		}
	}
	if c := deref(a.PostDeploymentCommand); c != "" {
		warn(&r, name, "post_deployment_command is not carried; Yawl runs a release command before the new version starts, not after.")
	}
	if deref(a.PreDeploymentContainer) != "" || deref(a.PostDeploymentContainer) != "" {
		warn(&r, name, "a deployment command's container is not carried; Yawl runs it in the app's own.")
	}
	if deref(a.CustomDockerRunOptions) != "" {
		warn(&r, name, "custom_docker_run_options are not carried; Yawl runs the container itself.")
	}

	if len(in.Storages) > 0 {
		var st struct {
			Persistent []struct {
				Name      string  `json:"name"`
				MountPath string  `json:"mount_path"`
				HostPath  *string `json:"host_path"`
			} `json:"persistent_storages"`
			Files []struct {
				MountPath string `json:"mount_path"`
			} `json:"file_storages"`
		}
		if err := json.Unmarshal(in.Storages, &st); err != nil {
			return compose.Result{}, fmt.Errorf("Coolify's storages: %w", err)
		}
		for _, p := range st.Persistent {
			v := spec.Volume{Name: volumeName(strings.TrimPrefix(p.Name, a.UUID+"-")), Path: p.MountPath}
			app.Volumes = append(app.Volumes, v)
			emptyVolume(&r, name, v, cmp.Or(deref(p.HostPath), "Coolify's volume "+p.Name))
		}
		for _, f := range st.Files {
			warn(&r, name, "the file at %s is not carried; put it in the image or a volume.", f.MountPath)
		}
	}

	svcs := []spec.Service{app}
	if len(in.Tasks) > 0 {
		var tasks []struct {
			Name      string `json:"name"`
			Enabled   bool   `json:"enabled"`
			Command   string `json:"command"`
			Frequency string `json:"frequency"`
		}
		if err := json.Unmarshal(in.Tasks, &tasks); err != nil {
			return compose.Result{}, fmt.Errorf("Coolify's scheduled tasks: %w", err)
		}
		for _, t := range tasks {
			n := name + "-" + slug(t.Name)
			if !t.Enabled {
				warn(&r, n, "is turned off in Coolify and is not carried.")
				continue
			}
			c := spec.Service{Name: n, Kind: spec.KindCron, Repo: app.Repo, Branch: app.Branch, Image: app.Image, Root: app.Root,
				Schedule: cronSchedule(t.Frequency), Command: shell(t.Command)}
			svcs = append(svcs, c)
		}
	}

	var dbList []struct {
		UUID  string `json:"uuid"`
		Name  string `json:"name"`
		Type  string `json:"database_type"`
		Image string `json:"image"`
	}
	if len(in.Databases) > 0 {
		if err := json.Unmarshal(in.Databases, &dbList); err != nil {
			return compose.Result{}, fmt.Errorf("Coolify's databases: %w", err)
		}
	}
	hosts := map[string]linkedDB{}
	for _, d := range dbList {
		hosts[d.UUID] = linkedDB{name: d.Name, kind: coolifyKinds[d.Type], image: d.Image, platform: d.Type}
	}
	link := newLinker(&r, name, hosts)
	nixpacks := false
	for i, e := range envs {
		_, shown := rawEnvs[i]["value"]
		if e.IsPreview {
			continue
		}
		if strings.HasPrefix(e.Key, "NIXPACKS_") {
			if !nixpacks {
				warn(&r, name, "NIXPACKS_* variables are not carried; Yawl builds with its own builder or Railpack.")
			}
			nixpacks = true
			continue
		}
		switch {
		case e.IsShownOnce:
			warn(&r, name, "%s is shown once in Coolify and cannot be read; set it with yawl env set %s %s.", e.Key, name, e.Key)
			continue
		case !shown:
			return compose.Result{}, errCoolifySecrets
		case e.IsRuntime != nil && !*e.IsRuntime:
			warn(&r, name, "%s is for the build only; set it with yawl env set %s %s --build.", e.Key, name, e.Key)
			continue
		}
		v := deref(e.RealValue)
		if e.RealValue == nil {
			v = deref(e.Value)
		}
		for _, s := range svcs {
			link.add(s.Name, e.Key, v)
		}
	}
	r.Services = append(svcs, r.Services...)
	return done(r)
}

func coolifyRepo(s string) string {
	switch {
	case strings.HasPrefix(s, "https://"), strings.HasPrefix(s, "git@"):
		return s
	case strings.Count(s, "/") == 1 && !strings.ContainsAny(s, ": "):
		return "https://github.com/" + s
	}
	return ""
}
