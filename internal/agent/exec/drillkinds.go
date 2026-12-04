package exec

import (
	"github.com/behzodhalil/yawl/internal/agent/runtime"
	"github.com/behzodhalil/yawl/internal/proto"
)

const (
	volumeDrillImage  = "alpine:3"
	volumeDrillMemory = 64 << 20
)

const drillPrelude = `set -e
log=/tmp/yawl-drill.log
up_within_seconds=120
still_loading=/tmp/yawl-drill.loading
up() {
	p=$1
	shift
	end=$(($(date +%s) + up_within_seconds))
	until "$@" >/dev/null 2>&1 </dev/null; do
		kill -0 "$p" 2>/dev/null || { cat "$log" >&2; exit 1; }
		[ ! -e "$still_loading" ] || { rm -f "$still_loading"; end=$(($(date +%s) + up_within_seconds)); }
		[ "$(date +%s)" -lt "$end" ] || { cat "$log" >&2; echo "the scratch server was not up after $up_within_seconds s" >&2; exit 1; }
		sleep 1
	done
}
`

const mysqlDrillScript = drillPrelude + `$INIT >"$log" 2>&1 || { cat "$log" >&2; exit 1; }
$SERVER --user=mysql --skip-networking </dev/null >>"$log" 2>&1 &
up $! $ADMIN -u root ping
$CLIENT -u root -e "CREATE DATABASE app; CREATE USER 'app'@'%'; GRANT ALL ON app.* TO 'app'@'%'"
"$@"
$CLIENT -u app -N -B -r -e "$COUNT_SQL" app
`

const mysqlTables = "FROM information_schema.TABLES WHERE TABLE_SCHEMA = 'app' AND TABLE_TYPE IN ('BASE TABLE', 'SYSTEM VERSIONED')"

const mysqlCountSQL = "SET SESSION group_concat_max_len = 1073741824; " +
	"SET @q = (SELECT GROUP_CONCAT(CONCAT('SELECT ', QUOTE(CONCAT(TABLE_SCHEMA, '.', TABLE_NAME)), ' AS n, COUNT(*) AS c FROM `app`.`', REPLACE(TABLE_NAME, '`', '``'), '`') SEPARATOR ' UNION ALL ') " + mysqlTables + "); " +
	"SET @q = CONCAT('SELECT COALESCE(JSON_OBJECTAGG(n, c), JSON_OBJECT()) FROM (', COALESCE(@q, 'SELECT '''' AS n, 0 AS c FROM DUAL WHERE FALSE'), ') t'); " +
	"PREPARE yawl_count FROM @q; EXECUTE yawl_count"

const mysqlBaselineSQL = "SELECT JSON_OBJECT('size', COALESCE(SUM(DATA_LENGTH + INDEX_LENGTH), 0), " +
	"'tables', COALESCE(JSON_OBJECTAGG(CONCAT(TABLE_SCHEMA, '.', TABLE_NAME), COALESCE(TABLE_ROWS, 0)), JSON_OBJECT())) " + mysqlTables

const mongoDrillScript = drillPrelude + `mongod --dbpath /data/db --bind_ip 127.0.0.1 --setParameter ttlMonitorEnabled=false --wiredTigerCacheSizeGB 0.25 </dev/null >"$log" 2>&1 &
up $! mongosh --nodb --quiet --eval 'connect(process.env.MONGO_URL).runCommand({ping: 1})'
"$@"
mongosh --nodb --quiet --eval "$COUNT_JS" </dev/null
`

func mongoTally(count string) string {
	return `const out = {size: 0, tables: {}};
for (const d of db.adminCommand({listDatabases: 1, nameOnly: true}).databases) {
	if (["admin", "config", "local"].includes(d.name)) continue;
	const s = db.getSiblingDB(d.name);
	const st = s.stats();
	out.size += Number(st.dataSize) + Number(st.indexSize);
	for (const c of s.getCollectionInfos({type: "collection"})) {
		if (!c.name.startsWith("system.")) out.tables[d.name + "." + c.name] = Number(s.getCollection(c.name).` + count + `);
	}
}
`
}

var (
	mongoCountJS    = "db = connect(process.env.MONGO_URL);\n" + mongoTally("countDocuments({})") + "print(JSON.stringify(out.tables));"
	mongoBaselineJS = mongoTally("estimatedDocumentCount()") + "print(JSON.stringify(out));"
)

const chDrillTables = "SELECT name FROM system.tables WHERE database = 'app' AND engine LIKE '%MergeTree' AND NOT startsWith(name, '.inner') ORDER BY name FORMAT TSVRaw"

const chDrillScript = drillPrelude + `mkdir -p /etc/clickhouse-server/users.d
cat >/etc/clickhouse-server/users.d/yawl-drill.xml <<'EOF'
<clickhouse><users><default remove="remove"/><app><password></password><networks><ip>127.0.0.1</ip><ip>::1</ip></networks><profile>default</profile><quota>default</quota><access_management>1</access_management></app></users></clickhouse>
EOF
chown -R clickhouse:clickhouse /var/lib/clickhouse
clickhouse su clickhouse:clickhouse clickhouse-server --config-file=/etc/clickhouse-server/config.xml </dev/null >"$log" 2>&1 &
up $! clickhouse-client --user app --query "SELECT 1"
"$@"
c() { clickhouse-client --user app "$@" </dev/null; }
c --query "` + chDrillTables + `" >/tmp/yawl-drill-tables
printf '{'
sep=
while IFS= read -r n; do
	r=$(c --param_n="$n" --query "SELECT concat(toJSONString(concat('app.', {n:String})), ':', toString(count())) FROM app.{n:Identifier} FORMAT TSVRaw")
	printf '%s%s' "$sep" "$r"
	sep=,
done </tmp/yawl-drill-tables
printf '}\n'
`

const chBaselineSQL = `SELECT concat('{"size":', toString((SELECT sum(bytes_on_disk) FROM system.parts WHERE database = 'app' AND active)), ',"tables":{', ` +
	`arrayStringConcat(groupArray(concat(toJSONString(concat(database, '.', name)), ':', toString(ifNull(total_rows, 0)))), ','), '}}') ` +
	`FROM system.tables WHERE database = 'app' AND engine LIKE '%MergeTree' AND NOT startsWith(name, '.inner') FORMAT TSVRaw`

const valkeyDrillScript = drillPrelude + `cd /data
tar -xf -
valkey-server --dir /data --appendonly yes --port 0 --unixsocket /tmp/yawl-drill.sock --replicaof 127.0.0.1 1 </dev/null >"$log" 2>&1 &
pong() {
	r=$(valkey-cli -s /tmp/yawl-drill.sock ping 2>&1) || :
	case $r in
	PONG) return 0 ;;
	*LOADING*) : >"$still_loading" ;;
	esac
	return 1
}
up $! pong
valkey-cli -s /tmp/yawl-drill.sock info keyspace | awk -F'[:=,]' '/^db[0-9]+:/ {n += $3} END {printf "{\"keys\":%.0f}\n", n}'
`

const valkeyBaselineScript = `valkey-cli -h "$1" info | awk -F'[:=,]' '/^used_memory:/ {m = $2 + 0} /^db[0-9]+:/ {n += $3} ` +
	`END {if (!m) exit 1; printf "{\"size\":0,\"tables\":{\"keys\":%.0f},\"used_memory\":%.0f}\n", n, m}'`

func valkeyBaseline(image, network, host, pw string) runtime.ContainerSpec {
	return clientSpec(engines["valkey"], image, network, host, pw, []string{"sh", "-c", valkeyBaselineScript, "sh", host})
}

const volumeDrillScript = "mkdir -p /drill && tar -C /drill -xf -"

type drillRecipe struct {
	memory   int64
	env      []string
	script   string
	baseline func(host string) []string
}

func mysqlBaseline(client, preface string) func(string) []string {
	return func(h string) []string {
		return []string{client, "-h", h, "-u", "app", "-N", "-B", "-r", "-e", preface + mysqlBaselineSQL, "app"}
	}
}

var drillRecipes = map[string]drillRecipe{
	"mysql": {memory: drillMemory, script: mysqlDrillScript,
		env:      []string{"INIT=mysqld --initialize-insecure --user=mysql", "SERVER=mysqld", "ADMIN=mysqladmin", "CLIENT=mysql", "COUNT_SQL=" + mysqlCountSQL},
		baseline: mysqlBaseline("mysql", "SET SESSION information_schema_stats_expiry = 0; ")},
	"mariadb": {memory: drillMemory, script: mysqlDrillScript,
		env:      []string{"INIT=mariadb-install-db --user=mysql --skip-test-db", "SERVER=mariadbd", "ADMIN=mariadb-admin", "CLIENT=mariadb", "COUNT_SQL=" + mysqlCountSQL},
		baseline: mysqlBaseline("mariadb", "")},
	"mongodb": {memory: 768 << 20, script: mongoDrillScript, env: []string{"MONGO_URL=mongodb://127.0.0.1:27017/?directConnection=true", "COUNT_JS=" + mongoCountJS},
		baseline: func(string) []string { return mongoShell(mongoBaselineJS) }},
	"clickhouse": {memory: 1536 << 20, script: chDrillScript,
		baseline: func(h string) []string {
			return []string{"clickhouse-client", "--host", h, "--user", "app", "--query", chBaselineSQL}
		}},
	"valkey": {memory: drillMemory, script: valkeyDrillScript},
}

func scratch(image string, memory int64, env, cmd []string) runtime.ContainerSpec {
	return runtime.ContainerSpec{Image: image, Labels: map[string]string{drillLabel: "1"}, Memory: memory, CPU: drillCPU, Env: env, Cmd: cmd}
}

func drillSpecFor(a proto.DrillArgs) (runtime.ContainerSpec, bool) {
	if a.Volume != "" {
		return scratch(volumeDrillImage, volumeDrillMemory, nil, []string{"sh", "-c", volumeDrillScript}), true
	}
	_, _, _, image := dbNames(a.Kind, a.Project, a.Env, a.Name, a.Version)
	if isPostgres(a.Kind) {
		return drillSpec(image), true
	}
	r, found := drillRecipes[a.Kind]
	if !found {
		return runtime.ContainerSpec{}, false
	}
	memory := r.memory
	if a.Kind == "valkey" {
		memory = max(memory, a.UsedMemoryBytes*3/2)
	}
	cmd := []string{"sh", "-c", r.script, "sh"}
	if load := engines[a.Kind].load; load != nil {
		cmd = append(cmd, load("localhost")...)
	}
	return scratch(image, memory, r.env, cmd), true
}
