package proto

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/behzodhalil/yawl/internal/spec"
)

const Version = 1

var ErrVersion = errors.New("protocol version mismatch")

const (
	TypeChallenge = "challenge"
	TypeHello     = "hello"
	TypeCommand   = "command"
	TypeResult    = "result"
	TypeHeartbeat = "heartbeat"
	TypeRenew     = "renew"
	TypeRenewed   = "renewed"
)

type Envelope struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Version int             `json:"version"`
	Body    json.RawMessage `json:"body"`
}

type Challenge struct {
	Nonce         []byte `json:"nonce"`
	ServerVersion string `json:"server_version,omitempty"`
}

type Hello struct {
	AgentVersion string `json:"agent_version"`
	Protocol     int    `json:"protocol"`
	ServerID     string `json:"server_id"`
	CertPEM      string `json:"cert_pem"`
	Sig          []byte `json:"sig"`
}

func AuthMessage(nonce []byte) []byte { return append([]byte("yawl-agent-auth\x00"), nonce...) }

type Renew struct {
	CSRPEM string `json:"csr_pem"`
}

type Renewed struct {
	CertPEM string `json:"cert_pem"`
}

type Heartbeat struct {
	Load1       float64 `json:"load1"`
	DiskUsedPct int     `json:"disk_used_pct"`
	Containers  int     `json:"containers"`
	OSName      string  `json:"os_name,omitempty"`
	OSID        string  `json:"os_id,omitempty"`
	Kernel      string  `json:"kernel,omitempty"`
	Cores       int     `json:"cores,omitempty"`
	UptimeS     int64   `json:"uptime_s,omitempty"`
	Reboot      bool    `json:"reboot,omitempty"`
}

const (
	CmdBuild           = "Build"
	CmdPull            = "Pull"
	CmdStart           = "Start"
	CmdHealthCheck     = "HealthCheck"
	CmdSwitchRoute     = "SwitchRoute"
	CmdDrain           = "Drain"
	CmdStop            = "Stop"
	CmdPrune           = "Prune"
	CmdReveal          = "Reveal"
	CmdEnsureDatabase  = "EnsureDatabase"
	CmdBackup          = "Backup"
	CmdRestore         = "Restore"
	CmdDeleteBackups   = "DeleteBackups"
	CmdCopyBackup      = "CopyBackup"
	CmdCleanup         = "Cleanup"
	CmdUnusedVolumes   = "UnusedVolumes"
	CmdTailscaleUp     = "TailscaleUp"
	CmdTailscaleDown   = "TailscaleDown"
	CmdTailscaleStatus = "TailscaleStatus"
	CmdOSStatus        = "OSStatus"
	CmdOSUpgrade       = "OSUpgrade"
	CmdLogDrain        = "LogDrain"
	CmdSnapshot        = "Snapshot"
	CmdImport          = "Import"
	CmdRelease         = "Release"
	CmdEnsureDomain    = "EnsureDomain"
	CmdRemoveRoute     = "RemoveRoute"
	CmdStatusPage      = "StatusPage"
	CmdLogs            = "Logs"
	CmdProbe           = "Probe"
	CmdInspect         = "Inspect"
	CmdReport          = "Report"
	CmdHash            = "Hash"
	CmdWatch           = "Watch"
	CmdCronSchedule    = "CronSchedule"
	CmdCronRemove      = "CronRemove"
	CmdCronRuns        = "CronRuns"
	CmdCronRunNow      = "CronRunNow"
	CmdMetrics         = "Metrics"
	CmdRemoveVolume    = "RemoveVolume"
	CmdBackupVolume    = "BackupVolume"
	CmdRestoreVolume   = "RestoreVolume"
	CmdQuery           = "Query"
	CmdDrill           = "Drill"
)

func Unrecorded(name string) bool {
	switch name {
	case CmdTailscaleStatus, CmdOSStatus, CmdOSUpgrade, CmdCleanup, CmdUnusedVolumes, CmdLogs, CmdProbe, CmdReveal, CmdEnsureDomain, CmdRemoveRoute, CmdStatusPage, CmdInspect, CmdReport, CmdHash, CmdWatch, CmdCronRuns, CmdCronRunNow, CmdMetrics, CmdNetwork,
		CmdFirewall, CmdFirewallKeep, CmdFirewallStatus, CmdFirewallUnban, CmdShipWAL,
		CmdQuery:
		return true
	}
	return false
}

type Command struct {
	Key  string          `json:"key"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type Result struct {
	Key    string          `json:"key"`
	OK     bool            `json:"ok"`
	Cause  string          `json:"cause,omitempty"`
	Output string          `json:"output,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
}

type BuildArgs struct {
	Repo, Branch, Commit, Image string
	Token                       string      `json:",omitempty"`
	Vars                        []SealedVar `json:",omitempty"`
	Keys                        []string    `json:",omitempty"`
	Env                         string      `json:",omitempty"`
	Builder                     string      `json:",omitempty"`
	Root                        string      `json:",omitempty"`
	Steps                       spec.Steps  `json:",omitempty"`
	NoCache                     bool        `json:",omitempty"`
	Push                        *PushTo     `json:",omitempty"`
}

type PushTo struct {
	Ref  string
	Auth *RegistryAuth `json:",omitempty"`
}
type StartArgs struct {
	Service, Env, Project, Deploy, Image, Kind string
	Port                                       int
	Vars                                       []SealedVar
	Volumes                                    []Volume
	Networks                                   []string `json:",omitempty"`
	CPUCores                                   float64  `json:"CPU,omitempty"`
	MemoryBytes                                int64    `json:"Memory,omitempty"`
	Replicas                                   int      `json:",omitempty"`
	Cmd                                        []string `json:",omitempty"`
}

type Volume struct{ Name, Path string }

var volPartRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

func VolumeName(project, env, service, name string) (string, error) {
	for _, p := range []string{project, env, service, name} {
		if !volPartRe.MatchString(p) {
			return "", fmt.Errorf("not a volume name part: %q", p)
		}
	}
	return "yawl_" + project + "_" + env + "_" + service + "_" + name, nil
}

type SealedVar struct {
	Key, Box string
	Build    bool          `json:",omitempty"`
	Source   *SecretSource `json:",omitempty"`
}

type SecretProvider string

const (
	ProviderDoppler   SecretProvider = "doppler"
	ProviderInfisical SecretProvider = "infisical"
	ProviderVault     SecretProvider = "vault"
)

type SecretSource struct {
	Provider       SecretProvider
	URL, Path      string `json:",omitempty"`
	Workspace, Env string `json:",omitempty"`
}
type HealthArgs struct {
	Container, Kind, Path string
	Port                  int
	Timeout               time.Duration
}

type SwitchArgs struct {
	Hosts     []string
	Container string
	Port      int
	Options   RouteOptions `json:",omitempty"`
	WaitCert  bool         `json:",omitempty"`
}

type RouteOptions struct {
	NoIndex     bool              `json:",omitempty"`
	Maintenance string            `json:",omitempty"`
	BasicUser   string            `json:",omitempty"`
	BasicHash   string            `json:",omitempty"`
	Redirect    map[string]string `json:",omitempty"`
	Status      string            `json:",omitempty"`
}
type DrainArgs struct {
	Container string
	Timeout   time.Duration
}
type StopArgs struct{ Container string }

type PruneArgs struct {
	Repo string
	Keep []string
}

type RevealArgs struct{ Box, To string }
type RevealData struct{ Box string }

type WatchArgs struct {
	URL string
	Key string
}

type CronJob struct {
	CPUCores                         float64 `json:"CPU,omitempty"`
	MemoryBytes                      int64   `json:"Memory,omitempty"`
	ID, Project, Env, Service, Image string
	Schedule, Timezone               string
	Cmd                              []string
	Vars                             []SealedVar
	Timeout                          time.Duration
	Label                            string
	Networks                         []string `json:",omitempty"`
}

type CronRemoveArgs struct{ ID string }

type CronRun struct {
	ID                string
	ScheduledAtMs     int64 `json:"ScheduledAt"`
	StartedAtMs       int64 `json:"StartedAt"`
	FinishedAtMs      int64 `json:"FinishedAt"`
	Exit              int
	Cause, Output     string
	Skipped, TimedOut bool
}

type CronRunsData struct {
	Running bool
	Runs    []CronRun
}

type BackupVolumeArgs struct {
	Project, Env, Service, Name string
	Storage                     Storage
	Key                         string
	RecoveryPubkey              string
	Drill                       bool `json:",omitempty"`
}

type RestoreVolumeArgs struct {
	Project, Env, Service, Name string
	Storage                     Storage
	Key                         string
	SHA256                      string
	RecoveryKey                 string
}

type RemoveVolumeArgs struct{ Name string }

type MetricsArgs struct {
	SinceMs  int64      `json:"Since"`
	LogWatch []LogWatch `json:",omitempty"`
}

type LogWatch struct {
	Rule, Project, Env, Service, Text string
}

type LogHit struct {
	Rule  string
	Lines int
	First string
}

type MetricsData struct{ Samples []Sample }

type Sample struct {
	HostsOK    bool
	At         int64
	Machine    MachineSample
	Containers []ContainerSample
	Visits     []VisitSample `json:",omitempty"`
	Hosts      []HostSample
	OOMs       []OOMSample `json:",omitempty"`
	LogHits    []LogHit    `json:",omitempty"`
}

type OOMSample struct {
	Project, Env, Service string
	Kills                 int
}

type MachineSample struct {
	CPUPctAllCores                 float64 `json:"CPU"`
	Mem, MemTotal, Disk, DiskTotal uint64
	Load                           float64
	NetRx, NetTx                   *int64 `json:",omitempty"`
}

type ContainerSample struct {
	Project, Env, Service string
	CPUPctOneCore         float64 `json:"CPU"`
	Mem                   uint64
}

type VisitSample struct {
	Host           string
	S2, S3, S4, S5 int64
	Bytes          int64
	Views          int64
	Visitors       int64
	Day            string
	Paths, Refs    map[string]int64 `json:",omitempty"`
}

type HostSample struct {
	Host      string
	Req, Err5 int64
	P95ms     int64
	Gap       bool
}

type HashArgs struct {
	Key  string
	Vars []SealedVar
}
type HashData struct{ Hashes []string }

type InspectArgs struct {
	Repo, Branch string
	Token        string   `json:",omitempty"`
	Keys         []string `json:",omitempty"`
	Env          string   `json:",omitempty"`
}

type InspectData struct {
	Commit     string   `json:"commit"`
	Dockerfile bool     `json:"dockerfile"`
	Language   string   `json:"language"`
	ReadsPort  bool     `json:"reads_port"`
	Port       int      `json:"port"`
	HealthPath string   `json:"health_path"`
	Missing    []string `json:"missing"`
	Warnings   []string `json:"warnings"`
	Builder    string   `json:"builder"`
	Static     bool     `json:"static"`
	Notes      []string `json:"notes"`
	Framework  string   `json:"framework,omitempty"`
}

type ReportData struct{ Running []Running }

type Running struct{ Project, Env, Service, Deploy, Image, Container string }

type BuildData struct {
	Image, Commit string
	Subject       string   `json:",omitempty"`
	Warnings      []string `json:",omitempty"`
}
type StartData struct{ Container string }

func NewCommand(key, name string, args any) (Command, error) {
	b, err := json.Marshal(args)
	return Command{Key: key, Name: name, Args: b}, err
}

func Encode(typ, id string, body any) ([]byte, error) {
	b, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return json.Marshal(Envelope{Type: typ, ID: id, Version: Version, Body: b})
}

func Decode(b []byte) (Envelope, error) {
	var e Envelope
	if err := json.Unmarshal(b, &e); err != nil {
		return e, err
	}
	if e.Version != Version {
		return e, fmt.Errorf("%w: got %d, want %d", ErrVersion, e.Version, Version)
	}
	return e, nil
}

type EnsureDatabaseArgs struct {
	Kind               string  `json:",omitempty"`
	PITR               bool    `json:",omitempty"`
	CPUCores           float64 `json:"CPU,omitempty"`
	MemoryBytes        int64   `json:"Memory,omitempty"`
	Project, Env, Name string
	Version            int
	Password           string
	RecoveryPubkey     string
	OutsidePort        int               `json:",omitempty"`
	Allow              []string          `json:",omitempty"`
	PublicIP           string            `json:",omitempty"`
	PrivateIP          string            `json:",omitempty"`
	PrivatePort        int               `json:",omitempty"`
	ShareWith          map[string]string `json:",omitempty"`
	ShareHere          bool              `json:",omitempty"`
}

type EnsureDatabaseData struct {
	PasswordBox, PasswordRecoveryBox, URLBox, URLRecoveryBox string            `json:",omitempty"`
	OutsideURLBox, OutsideURLRecoveryBox                     string            `json:",omitempty"`
	Shares                                                   map[string]string `json:",omitempty"`
	Here                                                     string            `json:",omitempty"`
}

type Storage struct {
	Endpoint, Bucket, Region, AccessKey, SecretKey string
	Insecure                                       bool `json:",omitempty"`
}

type BackupArgs struct {
	Kind               string `json:",omitempty"`
	Project, Env, Name string
	Version            int
	Password           string
	Storage            Storage
	Key                string
	RecoveryPubkey     string
	Base               bool `json:",omitempty"`
	Drill              bool `json:",omitempty"`
}

type DBStats struct {
	SizeBytes  int64            `json:"size"`
	Tables     map[string]int64 `json:"tables"`
	UsedMemory int64            `json:"used_memory,omitempty"`
}

type BackupData struct {
	Size        int64
	SHA256      string
	DrillKey    string   `json:",omitempty"`
	Stats       *DBStats `json:",omitempty"`
	RolesSHA256 string   `json:",omitempty"`
}

type DrillArgs struct {
	Kind, Volume          string
	Project, Env, Name    string
	Version               int
	Storage               Storage
	Key, SHA256, DrillKey string
	DBSizeBytes           int64
	UsedMemoryBytes       int64  `json:",omitempty"`
	RolesSHA256           string `json:",omitempty"`
}

type DrillData struct {
	Skipped   string `json:",omitempty"`
	RestoreMs int64
	Rows      map[string]int64
}

type RestoreArgs struct {
	Kind               string              `json:",omitempty"`
	Ensure             *EnsureDatabaseArgs `json:",omitempty"`
	Project, Env, Name string
	Version            int
	Password           string
	Storage            Storage
	Key                string
	SHA256             string
	RecoveryKey        string
	PITR               *PITRRestore `json:",omitempty"`
	RolesSHA256        string       `json:",omitempty"`
}

type PITRRestore struct {
	WAL            []string
	WALSHA256      []string
	At             string
	SourcePassword string
}

type TailscaleUpArgs struct{ AuthKey, Hostname string }

type OSStatus struct {
	Updates    int
	Security   int
	Reboot     bool
	RebootPkgs []string `json:",omitempty"`
	Auto       bool
	Installer  bool
	Running    bool
	Log        string `json:",omitempty"`
}

type TailscaleStatus struct {
	Running bool
	Outside bool   `json:",omitempty"`
	Address string `json:",omitempty"`
}

type CleanupArgs struct {
	AllCache bool `json:",omitempty"`
}

type CleanupData struct {
	Containers, Images int
	Freed              int64
}

type UnusedVolumesData struct{ Names []string }

type CopyBackupArgs struct {
	From, To Storage
	Key      string
}

type DeleteBackupsArgs struct {
	Storage Storage
	Keys    []string
}

type DeleteBackupsData struct{ Deleted []string }

type ImportArgs struct {
	Kind, Project, Env, Name string
	Version                  int
	Password                 string
	URL                      string `json:",omitempty"`
	Path                     string `json:",omitempty"`
}

type QueryArgs struct {
	Kind, Project, Env, Name string
	Version                  int
	Password                 string
	SQL                      string
	Write                    bool `json:",omitempty"`
}

type QueryData struct {
	Columns []string    `json:"columns"`
	Rows    [][]*string `json:"rows"`
	More    bool        `json:"more,omitempty"`
	Changed *int64      `json:"changed,omitempty"`
}

type SnapshotArgs struct {
	Kind               string `json:",omitempty"`
	Project, Env, Name string
	Version            int
	Password           string
}

type SnapshotData struct {
	Path string
	Size int64
}

type ReleaseArgs struct {
	CPUCores                           float64 `json:"CPU,omitempty"`
	MemoryBytes                        int64   `json:"Memory,omitempty"`
	Project, Env, Service, Image, Kind string
	Deploy                             string
	Port                               int
	Cmd                                []string
	Vars                               []SealedVar
	Timeout                            time.Duration
	Volumes                            []Volume `json:",omitempty"`
	Networks                           []string `json:",omitempty"`
}

const CmdRehearse = "Rehearse"

type RehearseDB struct {
	Name                  string
	Version               int
	Vars                  []string
	Key, SHA256, DrillKey string
	SizeBytes             int64
	RolesSHA256           string `json:",omitempty"`
}

type RehearseArgs struct {
	Release   ReleaseArgs
	Storage   Storage
	Databases []RehearseDB
}

type TableLock struct {
	Database, Table, Mode string
	HeldMs                int64
}

type RehearseData struct {
	Skipped    string `json:",omitempty"`
	RestoreMs  int64
	ReleaseMs  int64
	Locks      []TableLock `json:",omitempty"`
	Unmeasured string      `json:",omitempty"`
}

type EnsureDomainArgs struct {
	Host, ExpectIP, Container string
	Port                      int
	Upstream                  string       `json:",omitempty"`
	Options                   RouteOptions `json:",omitempty"`
}

type DNSState string

const (
	DNSOK    DNSState = "ok"
	DNSWrong DNSState = "wrong"
)

type CertState string

const (
	CertIssued  CertState = "issued"
	CertPending CertState = "pending"
)

type EnsureDomainData struct {
	DNS       DNSState
	DNSDetail string
	Cert      CertState
}

type RemoveRouteArgs struct{ Host string }

type StatusPageArgs struct{ ID, HTML string }

type LogsArgs struct {
	Project, Env, Service, Query string
	Since                        time.Time
	Limit                        int
	Vars                         []SealedVar
	Drain                        bool      `json:",omitempty"`
	Stream                       LogStream `json:",omitempty"`
}

type LogStream string

const (
	StreamStdout LogStream = ""
	StreamStderr LogStream = "stderr"
)

type LogsData struct {
	Lines []LogsLine
	Drain bool `json:",omitempty"`
}

type LogDrainArgs struct {
	URL, User, TokenBox, Server string
	Off                         bool `json:",omitempty"`
}

type LogsLine struct {
	Time         time.Time
	Deploy, Text string
	Stream       LogStream `json:",omitempty"`
}

type ProbeArgs struct {
	Container, Kind, Path string
	Port                  int
}

const FirewallTrial = 2 * time.Minute

const CmdNetwork = "Network"

type NetworkArgs struct {
	Address    string
	ListenPort int
	Peers      []Peer
}

type Peer struct{ PublicKey, Endpoint, AllowedIP string }

type NetworkData struct {
	HandshakesMs map[string]int64 `json:"handshakes"`
}

const (
	CmdFirewall       = "Firewall"
	CmdFirewallKeep   = "FirewallKeep"
	CmdFirewallStatus = "FirewallStatus"
	CmdFirewallUnban  = "FirewallUnban"
)

type FwProto string

const (
	FwTCP  FwProto = "tcp"
	FwUDP  FwProto = "udp"
	FwBoth FwProto = "both"
)

type Exposure string

const (
	ExposureEveryone Exposure = "everyone"
	ExposureSome     Exposure = "some"
	ExposureClosed   Exposure = "closed"
)

type FwRule struct {
	Proto FwProto  `json:"proto"`
	Port  int      `json:"port"`
	From  []string `json:"from,omitempty"`
}

type FirewallArgs struct {
	On      bool
	Allow   []FwRule
	Block   []string
	SSHFrom []string
	Peers   []string
	Kept    []FwRule
	Trial   bool
	Version string
}

type FirewallKeepArgs struct{ Version string }

type FirewallUnbanArgs struct{ IP string }

type FwPort struct {
	Proto    FwProto  `json:"proto"`
	Port     int      `json:"port"`
	Address  string   `json:"address"`
	Process  string   `json:"process,omitempty"`
	Exposure Exposure `json:"exposure"`
}

type FwBan struct {
	IP      string `json:"ip"`
	UntilMs int64  `json:"until"`
}

type FirewallStatus struct {
	On           bool     `json:"on"`
	Available    bool     `json:"available"`
	UFW          bool     `json:"ufw"`
	Version      string   `json:"version"`
	TrialUntilMs int64    `json:"trial_until,omitempty"`
	Bans         []FwBan  `json:"bans"`
	Ports        []FwPort `json:"ports"`
}

const CmdShipWAL = "ShipWAL"

type ShipWALArgs struct {
	Project, Env, Name string
	Storage            Storage
	KeyPrefix          string
	RecoveryPubkey     string
	Remove             []string `json:",omitempty"`
}

type WALBatch struct {
	Key, First, Last string
	Size             int64
	SHA256           string
	Files            []string
}

const WALBatchMax = 64

type ShipWALData struct {
	Batch        *WALBatch `json:",omitempty"`
	PendingBytes int64     `json:"Pending"`
}

type RegistryAuth struct{ Username, Token string }

type PullArgs struct {
	Ref, Tag string
	Auth     *RegistryAuth `json:",omitempty"`
}

type PullData struct{ Digest string }

const (
	TypeTermOpen   = "term.open"
	TypeTermIn     = "term.in"
	TypeTermResize = "term.resize"
	TypeTermClose  = "term.close"
	TypeTermOut    = "term.out"
	TypeTermEnd    = "term.end"
)

type TermOpen struct {
	ID, Container string
	Cols, Rows    int
}

type TermData struct {
	ID   string
	Data []byte
}

type TermResize struct {
	ID         string
	Cols, Rows int
}

type TermEnd struct{ ID, Cause string }
