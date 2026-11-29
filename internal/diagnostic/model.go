package diagnostic

import "time"

const Version = 1

type Capture struct {
	Version       int           `json:"version"`
	Workload      string        `json:"workload"`
	Interval      time.Duration `json:"interval_ns"`
	HostHierarchy bool          `json:"host_hierarchy"`
	Scopes        []string      `json:"scopes_leaf_first"`
	Samples       []Sample      `json:"samples"`
}

type Sample struct {
	At        time.Time     `json:"at"`
	Elapsed   time.Duration `json:"elapsed_ns"`
	ReadTime  time.Duration `json:"read_ns"`
	NodePSI   *uint64       `json:"node_cpu_some_us,omitempty"`
	NodeIssue string        `json:"node_issue,omitempty"`
	Scopes    []Reading     `json:"scopes"`
}

type Reading struct {
	Generation uint64   `json:"generation"`
	CPU        *CPU     `json:"cpu,omitempty"`
	Quota      string   `json:"cpu_max,omitempty"`
	PSI        *uint64  `json:"cpu_some_us,omitempty"`
	Local      *uint64  `json:"runqueue_throttled_us,omitempty"`
	Issues     []string `json:"issues,omitempty"`
}

type CPU struct {
	Usage uint64     `json:"usage_us"`
	Band  *Bandwidth `json:"bandwidth,omitempty"`
}

type Bandwidth struct {
	Periods   uint64 `json:"periods"`
	Throttled uint64 `json:"throttled_periods"`
	Time      uint64 `json:"throttled_us"`
}

type Request struct {
	Offered   time.Time `json:"offered_at"`
	Completed time.Time `json:"completed_at"`
	OK        bool      `json:"ok"`
}

type Latency struct {
	Version  int       `json:"version"`
	Workload string    `json:"workload"`
	Profile  string    `json:"profile"`
	Windows  []Traffic `json:"windows"`
}

type Traffic struct {
	Start      time.Time `json:"start"`
	End        time.Time `json:"end"`
	Offered    uint64    `json:"offered"`
	Successful uint64    `json:"successful"`
	Failed     uint64    `json:"failed"`
	Buckets    []uint64  `json:"successful_latency_buckets"`
}

type Tail struct {
	LowerMS int  `json:"lower_ms"`
	UpperMS *int `json:"upper_ms,omitempty"`
}

type ScopeEvidence struct {
	Scope        string     `json:"scope"`
	Quota        string     `json:"cpu_max,omitempty"`
	UsageUS      *uint64    `json:"usage_delta_us,omitempty"`
	Bandwidth    *Bandwidth `json:"bandwidth_delta,omitempty"`
	PressurePct  *float64   `json:"cpu_some_percent,omitempty"`
	LocalDelayUS *uint64    `json:"runqueue_throttled_delta_us,omitempty"`
	Issues       []string   `json:"issues,omitempty"`
}

type Window struct {
	Start      time.Time       `json:"start"`
	End        time.Time       `json:"end"`
	Mechanism  string          `json:"mechanism"`
	Latency    string          `json:"latency_status"`
	NodePSIPct *float64        `json:"node_cpu_some_percent,omitempty"`
	Evidence   []ScopeEvidence `json:"evidence"`
	Traffic    *Traffic        `json:"traffic,omitempty"`
	P99        *Tail           `json:"p99,omitempty"`
	Issues     []string        `json:"issues,omitempty"`
}

type Report struct {
	Version       int      `json:"version"`
	Workload      string   `json:"workload"`
	HostHierarchy bool     `json:"host_hierarchy"`
	SLOMS         int      `json:"slo_ms"`
	MinRequests   uint64   `json:"minimum_successful_requests"`
	PSIPct        float64  `json:"pressure_threshold_percent"`
	Windows       []Window `json:"windows"`
}
