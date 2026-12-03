package cli

import (
	"context"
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

	"github.com/behzodhalil/yawl/internal/compose"
	"github.com/behzodhalil/yawl/internal/imports"
)

var importFiles = map[string]string{"render": "render.yaml", "fly": "fly.toml", "caprover": "captain-definition", "kamal": "config/deploy.yml", "dokku": "", "heroku": "Procfile"}

func importCmd(ctx context.Context, args []string) error {
	usage := errors.New("usage: yawl import render|fly|caprover|kamal|dokku|heroku [file], or yawl import coolify|dokploy <app id> --url <dashboard>; then [-f yawl.yaml] [--server <name>] [--project <name>] [--apply] [--yes]")
	if len(args) == 0 {
		return usage
	}
	platform := args[0]
	if platform == "coolify" || platform == "dokploy" {
		return importAPI(ctx, platform, args[1:])
	}
	src, ok := importFiles[platform]
	if !ok {
		return usage
	}
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fl := importFlags(fs)
	var storage, config, name *string
	switch platform {
	case "dokku":
		storage = fs.String("storage", "", "storage:list's output, saved to a file")
	case "heroku":
		config = fs.String("config", "", "heroku config --json's output, saved to a file")
	}
	if platform == "dokku" || platform == "heroku" {
		name = fs.String("name", "", "the app's name (default: the folder's name)")
	}
	pos, err := parse(fs, args[1:])
	if err != nil {
		return err
	}
	if name != nil && *name == "" {
		*name = folder()
	}
	if len(pos) > 0 {
		src = pos[0]
	} else if src == "" {
		return errors.New("usage: yawl import dokku <config:export output> [--storage <storage:list output>] [--name <app>]")
	}
	body, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	var res compose.Result
	switch platform {
	case "render":
		res, err = imports.Render(body)
	case "fly":
		res, err = imports.Fly(body)
	case "caprover":
		res, err = imports.CapRover(body, folder())
	case "kamal":
		res, err = imports.Kamal(body)
	case "dokku":
		var st []byte
		if *storage != "" {
			if st, err = os.ReadFile(*storage); err != nil {
				return err
			}
		}
		res, err = imports.Dokku(body, st, *name)
	case "heroku":
		var app, cfg []byte
		if app, err = os.ReadFile(filepath.Join(filepath.Dir(src), "app.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if *config != "" {
			if cfg, err = os.ReadFile(*config); err != nil {
				return err
			}
		}
		res, err = imports.Heroku(body, app, cfg, *name)
	}
	if err != nil {
		return err
	}
	return addImport(ctx, res, filepath.Dir(src), filepath.Base(src), fl)
}

func importAPI(ctx context.Context, platform string, args []string) error {
	fs := flag.NewFlagSet("import", flag.ContinueOnError)
	fl := importFlags(fs)
	base := fs.String("url", "", "the dashboard's address, like https://"+platform+".example.com")
	name := fs.String("name", "", "the service's name (default: the app's name on "+platform+")")
	pos, err := parse(fs, args)
	if err != nil {
		return err
	}
	tokenVar := strings.ToUpper(platform) + "_TOKEN"
	if len(pos) != 1 || *base == "" {
		return fmt.Errorf("usage: yawl import %s <app id> --url <dashboard> [--name <service>]; the API token is read from %s or asked for", platform, tokenVar)
	}
	token := os.Getenv(tokenVar)
	if token == "" {
		if token, err = readHidden(platform + " API token: "); err != nil {
			return err
		}
	}
	token = strings.TrimSpace(token)
	get := func(path string, optional bool) ([]byte, error) {
		req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(*base, "/")+path, nil)
		if err != nil {
			return nil, err
		}
		if platform == "coolify" {
			req.Header.Set("Authorization", "Bearer "+token)
		} else {
			req.Header.Set("x-api-key", token)
		}
		req.Header.Set("Accept", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		body, err := io.ReadAll(io.LimitReader(res.Body, 64<<20))
		switch {
		case err != nil:
			return nil, err
		case optional && res.StatusCode == http.StatusNotFound:
			return nil, nil
		case res.StatusCode == http.StatusUnauthorized || res.StatusCode == http.StatusForbidden:
			return nil, fmt.Errorf("%s refused the token (%s)", platform, res.Status)
		case res.StatusCode == http.StatusTooManyRequests && platform == "dokploy":
			return nil, errors.New("Dokploy's rate limit stopped the key (a new key allows 10 requests a day); make one with the rate limit turned off, or try again tomorrow")
		case res.StatusCode >= 300:
			return nil, fmt.Errorf("%s %s: %s %s", platform, path, res.Status, strings.TrimSpace(string(body[:min(len(body), 300)])))
		}
		return body, nil
	}
	id := url.QueryEscape(pos[0])
	var res compose.Result
	switch platform {
	case "coolify":
		app := "/api/v1/applications/" + url.PathEscape(pos[0])
		var in imports.CoolifyAPI
		for _, f := range []struct {
			to       *[]byte
			path     string
			optional bool
		}{{&in.App, app, false}, {&in.Envs, app + "/envs", false}, {&in.Storages, app + "/storages", true},
			{&in.Tasks, app + "/scheduled-tasks", true}, {&in.Databases, "/api/v1/databases", false}} {
			if *f.to, err = get(f.path, f.optional); err != nil {
				return err
			}
		}
		res, err = imports.Coolify(in, *name)
	case "dokploy":
		var in imports.DokployAPI
		if in.App, err = get("/api/application.one?applicationId="+id, false); err != nil {
			return err
		}
		if in.Schedules, err = get("/api/schedule.list?scheduleType=application&id="+id, true); err != nil {
			return err
		}
		if in.Databases, err = dokployDatabases(in.App, get); err != nil {
			return err
		}
		res, err = imports.Dokploy(in, *name)
	}
	if err != nil {
		return err
	}
	return addImport(ctx, res, ".", platform, fl)
}

func dokployDatabases(app []byte, get func(string, bool) ([]byte, error)) ([]imports.DokployDatabase, error) {
	var a struct {
		EnvironmentID string `json:"environmentId"`
	}
	json.Unmarshal(app, &a)
	if a.EnvironmentID == "" {
		return nil, nil
	}
	body, err := get("/api/project.all", false)
	if err != nil {
		return nil, err
	}
	var projects []struct {
		Environments []map[string]json.RawMessage `json:"environments"`
	}
	if err := json.Unmarshal(body, &projects); err != nil {
		return nil, fmt.Errorf("Dokploy's projects: %w", err)
	}
	var out []imports.DokployDatabase
	for _, p := range projects {
		for _, e := range p.Environments {
			var eid string
			if json.Unmarshal(e["environmentId"], &eid); eid != a.EnvironmentID {
				continue
			}
			for router := range imports.DokployRouters {
				var dbs []map[string]any
				json.Unmarshal(e[router], &dbs)
				for _, d := range dbs {
					dbID, _ := d[router+"Id"].(string)
					b, err := get("/api/"+router+".one?"+router+"Id="+url.QueryEscape(dbID), false)
					if err != nil {
						return nil, err
					}
					out = append(out, imports.DokployDatabase{Router: router, Body: b})
				}
			}
		}
	}
	return out, nil
}
