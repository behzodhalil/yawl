package templates

import (
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/behzodhalil/yawl/internal/spec"
)

func TestTemplatesParse(t *testing.T) {
	shellVar := regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)`)
	var ids []string
	for _, tp := range All() {
		ids = append(ids, tp.ID)
		names, dbs := map[string]bool{}, map[string]bool{}
		for _, s := range tp.Services {
			names[s.Name] = true
			if spec.IsDatabase(s.Kind) {
				dbs[s.Name] = true
			}
			if s.Memory == 0 {
				t.Errorf("%s/%s has no memory limit", tp.ID, s.Name)
			}
		}
		keys := map[string]bool{}
		for _, v := range tp.Vars {
			keys[v.Service+"/"+v.Key] = true
			if !names[v.Service] || !slices.Contains([]string{"fixed", "generate", "ask", "ref"}, v.Kind) {
				t.Errorf("%s: var %+v", tp.ID, v)
			}
			if db, ok := strings.CutSuffix(v.Value, ".url"); v.Kind == "ref" && (!ok || !dbs[db]) {
				t.Errorf("%s: %s refers to %s, not a database of the template", tp.ID, v.Key, v.Value)
			}
			if v.Kind == "ask" && v.Label == "" {
				t.Errorf("%s: %s asks without a question", tp.ID, v.Key)
			}
		}
		for _, s := range tp.Services {
			for _, arg := range s.Command {
				for _, m := range shellVar.FindAllStringSubmatch(arg, -1) {
					if !keys[s.Name+"/"+m[1]] && !strings.Contains(arg, m[1]+"=") {
						t.Errorf("%s/%s: the command reads $%s, which the template does not set", tp.ID, s.Name, m[1])
					}
				}
			}
		}
		if !slices.Contains([]string{"backend", "content", "analytics", "automation", "tools"}, tp.Category) {
			t.Errorf("%s: category %q", tp.ID, tp.Category)
		}
		if tp.Title == "" || tp.Line == "" || tp.Memory == "" || tp.Note == "" {
			t.Errorf("%+v", tp)
		}
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{
		"activepieces", "actual-budget", "authentik", "bookstack", "directus", "docmost", "docuseal", "excalidraw", "forgejo", "ghost",
		"gitea", "glitchtip", "grafana-loki", "hasura", "hedgedoc", "linkding", "listmonk", "litellm", "logto", "matomo", "mattermost",
		"meilisearch", "memos", "metabase", "n8n", "nocodb", "node-red", "ntfy", "open-webui", "paperless-ngx", "planka", "plausible",
		"pocketbase", "postgrest", "qdrant", "stirling-pdf", "twenty", "typesense", "umami", "unleash", "uptime-kuma", "vaultwarden",
		"vikunja", "wiki-js", "windmill", "wordpress"}) {
		t.Fatal(ids)
	}
	g, ok := Get("grafana-loki")
	if !ok || len(g.Services) != 2 || g.Services[0].Image != "grafana/grafana:11.6" || g.Services[1].Kind != spec.KindWorker || g.Memory != "1GB" {
		t.Fatalf("%+v", g)
	}
	pb, _ := Get("pocketbase")
	if s := pb.Services[0]; !pb.New || pb.Category != "backend" || s.Port != 8090 || s.Memory != 256e6 || s.BackupAt == "" || s.Volumes[0].Path != "/pb_data" {
		t.Fatalf("%+v", pb)
	}
	if _, ok := Get("nope"); ok {
		t.Fatal("unknown id found")
	}
}

func TestTemplateIcons(t *testing.T) {
	bad := regexp.MustCompile(`(?i)<script|\son[a-z]+=|<foreignobject|href="(https?:|javascript:|//)`)
	for _, tp := range All() {
		if len(tp.Icons) == 0 {
			t.Errorf("%s has no icon", tp.ID)
		}
		for _, svg := range tp.Icons {
			if !strings.HasPrefix(strings.TrimSpace(svg), "<svg") || bad.MatchString(svg) {
				t.Errorf("%s: unsafe or not an svg: %.80s", tp.ID, svg)
			}
		}
	}
	if g, _ := Get("grafana-loki"); len(g.Icons) != 2 {
		t.Fatalf("grafana-loki icons %d", len(g.Icons))
	}
}

func TestTemplateImages(t *testing.T) {
	want := map[string]string{
		"activepieces": "ghcr.io/activepieces/activepieces:0.94.0-hotfix.1", "actual-budget": "actualbudget/actual-server:26.12.0",
		"authentik": "ghcr.io/goauthentik/server:2026.11.0", "bookstack": "lscr.io/linuxserver/bookstack:26.09.3",
		"directus": "directus/directus:12.6.1", "docmost": "docmost/docmost:0.98.1", "docuseal": "docuseal/docuseal:3.4.1",
		"excalidraw": "excalidraw/excalidraw@sha256:f7ee194addd607bf831d2af0f0a34463dd4225e426cf35199ef0b12a803398e9", "ghost": "ghost:6.75.0",
		"forgejo": "codeberg.org/forgejo/forgejo:17.0.2", "gitea": "gitea/gitea:28.3.0",
		"glitchtip": "glitchtip/glitchtip:7.0.0", "grafana": "grafana/grafana:11.6", "hasura": "hasura/graphql-engine:v2.51.9",
		"hedgedoc": "quay.io/hedgedoc/hedgedoc:1.12.3", "linkding": "sissbruecker/linkding:1.47.0", "listmonk": "listmonk/listmonk:v6.2.0",
		"litellm": "ghcr.io/berriai/litellm:v1.112.1", "logto": "svhd/logto:1.46.0", "logto-admin": "svhd/logto:1.46.0",
		"loki": "grafana/loki:3", "matomo": "matomo:6.0.0-apache", "mattermost": "mattermost/mattermost-team-edition:12.1.1",
		"meilisearch": "getmeili/meilisearch:v1.56.1", "memos": "neosmemo/memos:26.11.3", "metabase": "metabase/metabase:v0.65.3.3",
		"n8n": "n8nio/n8n:2.46.6", "nocodb": "nocodb/nocodb:2026.10.1", "node-red": "nodered/node-red:5.0.10",
		"ntfy": "binwiederhier/ntfy:v2.38.3", "open-webui": "ghcr.io/open-webui/open-webui:v0.13.5",
		"paperless-ngx": "ghcr.io/paperless-ngx/paperless-ngx:3.5.1", "planka": "ghcr.io/plankanban/planka:2.3.1",
		"plausible": "ghcr.io/plausible/community-edition:v3.2.1", "pocketbase": "ghcr.io/muchobien/pocketbase:0.42.3",
		"postgrest": "postgrest/postgrest:v16.6", "qdrant": "qdrant/qdrant:v1.20.3", "stirling-pdf": "stirlingtools/stirling-pdf:3.5.0",
		"twenty": "twentycrm/twenty:v2.67.0", "twenty-worker": "twentycrm/twenty:v2.67.0", "typesense": "typesense/typesense:30.2",
		"umami": "ghcr.io/umami-software/umami:postgresql-v2.20.2", "unleash": "unleashorg/unleash-server:8.3.1",
		"uptime-kuma": "louislam/uptime-kuma:2.5.9", "vaultwarden": "vaultwarden/server:1.37.5", "vikunja": "vikunja/vikunja:2.8.0",
		"wiki-js": "ghcr.io/requarks/wiki:3.8.0", "windmill": "ghcr.io/windmill-labs/windmill:1.898.0", "wordpress": "wordpress:7.1.5-apache"}
	floating := []string{"", "latest", "stable", "main", "master", "nightly", "next", "beta", "edge", "dev"}
	for _, tp := range All() {
		for _, s := range tp.Services {
			if s.Image == "" {
				continue
			}
			if w := want[s.Name]; s.Image != w {
				t.Errorf("%s: %s, want %s", s.Name, s.Image, w)
			}
			tag := strings.TrimPrefix(s.Image, spec.ImageName(s.Image))
			if tag = strings.TrimPrefix(tag, ":"); slices.Contains(floating, tag) {
				t.Errorf("%s: %s does not pin a version", s.Name, s.Image)
			}
		}
	}
}
