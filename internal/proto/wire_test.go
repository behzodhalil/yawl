package proto

import (
	"encoding/json"
	"testing"
)

func TestRenamedFieldsKeepWireNames(t *testing.T) {
	cases := []struct {
		value any
		want  string
	}{
		{MachineSample{CPUPctAllCores: 1.5}, `{"CPU":1.5,"Mem":0,"MemTotal":0,"Disk":0,"DiskTotal":0,"Load":0}`},
		{MachineSample{}, `{"CPU":0,"Mem":0,"MemTotal":0,"Disk":0,"DiskTotal":0,"Load":0}`},
		{ContainerSample{CPUPctOneCore: 2.5}, `{"Project":"","Env":"","Service":"","CPU":2.5,"Mem":0}`},
		{StartArgs{CPUCores: 0.5, MemoryBytes: 512}, `{"Service":"","Env":"","Project":"","Deploy":"","Image":"","Kind":"","Port":0,"Vars":null,"Volumes":null,"CPU":0.5,"Memory":512}`},
		{StartArgs{}, `{"Service":"","Env":"","Project":"","Deploy":"","Image":"","Kind":"","Port":0,"Vars":null,"Volumes":null}`},
		{CronJob{CPUCores: 0.5, MemoryBytes: 512}, `{"CPU":0.5,"Memory":512,"ID":"","Project":"","Env":"","Service":"","Image":"","Schedule":"","Timezone":"","Cmd":null,"Vars":null,"Timeout":0,"Label":""}`},
		{EnsureDatabaseArgs{CPUCores: 0.5, MemoryBytes: 512}, `{"CPU":0.5,"Memory":512,"Project":"","Env":"","Name":"","Version":0,"Password":"","RecoveryPubkey":""}`},
		{ReleaseArgs{CPUCores: 0.5, MemoryBytes: 512}, `{"CPU":0.5,"Memory":512,"Project":"","Env":"","Service":"","Image":"","Kind":"","Deploy":"","Port":0,"Cmd":null,"Vars":null,"Timeout":0}`},
		{MetricsArgs{SinceMs: 7}, `{"Since":7}`},
		{CronRun{ID: "r", ScheduledAtMs: 1, StartedAtMs: 2, FinishedAtMs: 3}, `{"ID":"r","ScheduledAt":1,"StartedAt":2,"FinishedAt":3,"Exit":0,"Cause":"","Output":"","Skipped":false,"TimedOut":false}`},
		{FwBan{IP: "192.0.2.9", UntilMs: 9}, `{"ip":"192.0.2.9","until":9}`},
		{FirewallStatus{TrialUntilMs: 9}, `{"on":false,"available":false,"ufw":false,"version":"","trial_until":9,"bans":null,"ports":null}`},
		{FirewallStatus{}, `{"on":false,"available":false,"ufw":false,"version":"","bans":null,"ports":null}`},
		{NetworkData{HandshakesMs: map[string]int64{"k": 5}}, `{"handshakes":{"k":5}}`},
		{ShipWALData{PendingBytes: 4}, `{"Pending":4}`},
		{FwRule{Proto: FwBoth, Port: 443}, `{"proto":"both","port":443}`},
		{FwPort{Proto: FwTCP, Port: 22, Exposure: ExposureSome}, `{"proto":"tcp","port":22,"address":"","exposure":"some"}`},
		{SecretSource{Provider: ProviderVault}, `{"Provider":"vault"}`},
		{LogsLine{Stream: StreamStderr}, `{"Time":"0001-01-01T00:00:00Z","Deploy":"","Text":"","Stream":"stderr"}`},
		{LogsLine{Stream: StreamStdout}, `{"Time":"0001-01-01T00:00:00Z","Deploy":"","Text":""}`},
		{EnsureDomainData{DNS: DNSOK, Cert: CertPending}, `{"DNS":"ok","DNSDetail":"","Cert":"pending"}`},
	}
	for _, c := range cases {
		b, err := json.Marshal(c.value)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != c.want {
			t.Errorf("%T\n got %s\nwant %s", c.value, b, c.want)
		}
	}
}
