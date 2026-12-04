// Package acquisition owns bounded command admission and replayable evidence.
// Callers supply transport bytes and monotonic time; it opens no transport itself.
package acquisition

import (
	"bytes"
	"fmt"
	"math"
	"sort"
	"strings"
	"vehicleflightrecorder.local/core/obd"
)

const Second int64 = 1_000_000_000
const MaxRawBytes = 512 << 10
const MaxTransactions = 512

type Schedule struct {
	Key        string `json:"key"`
	IntervalNS int64  `json:"interval_ns"`
	TimeoutNS  int64  `json:"timeout_ns"`
	Priority   int    `json:"priority"`
}
type Raw struct {
	Sequence    int    `json:"sequence"`
	Generation  int    `json:"generation"`
	Transaction string `json:"transaction_id"`
	Kind        string `json:"kind"`
	NS          int64  `json:"monotonic_ns"`
	Bytes       []byte `json:"bytes_base64"`
	SessionID   string `json:"session_id,omitempty"`
}
type Transaction struct {
	ID            string   `json:"id"`
	Generation    int      `json:"generation"`
	Key           string   `json:"key"`
	StartNS       int64    `json:"start_ns"`
	SentNS        *int64   `json:"sent_ns"`
	EndNS         *int64   `json:"end_ns"`
	Outcome       string   `json:"outcome"`
	AcceptedBytes int      `json:"accepted_bytes"`
	RawRefs       []int    `json:"raw_refs"`
	AdapterStatus []string `json:"adapter_status"`
}
type Observation struct {
	Transaction   string  `json:"transaction_id"`
	Generation    int     `json:"generation"`
	ECU           string  `json:"ecu"`
	Signal        string  `json:"signal_id"`
	Value         float64 `json:"value"`
	Unit          string  `json:"unit"`
	ReceiveNS     int64   `json:"receive_ns"`
	MappedMS      int64   `json:"mapped_unix_ms"`
	MeasurementMS *int64  `json:"measurement_unix_ms"`
	Decoder       string  `json:"decoder_version"`
}
type Statistics struct {
	Key          string  `json:"key"`
	ECU          string  `json:"ecu"`
	Count        int     `json:"count"`
	Rate         float64 `json:"rate_hz"`
	MaxGapNS     int64   `json:"maximum_gap_ns"`
	LatencyMinNS int64   `json:"latency_min_ns"`
	LatencyP95NS int64   `json:"latency_p95_ns"`
}
type LiveConfiguration struct {
	PollingPolicy      string       `json:"polling_policy,omitempty"`
	StartupSyncVersion string       `json:"startup_sync_version,omitempty"`
	AppVersion         string       `json:"app_version"`
	BridgeVersion      int64        `json:"bridge_version"`
	ReferenceNote      string       `json:"reference_note"`
	SensorRefresh      string       `json:"sensor_refresh_rate"`
	EnhancedPack       string       `json:"enhanced_pack"`
	StartOrigin        string       `json:"start_origin,omitempty"`
	PolicyVersion      string       `json:"policy_version,omitempty"`
	MaximumDurationNS  int64        `json:"maximum_duration_ns"`
	MinimumAdmissionNS int64        `json:"minimum_admission_ns"`
	SessionID          string       `json:"session_id"`
	Origin             string       `json:"origin"`
	OperatingState     string       `json:"operating_state"`
	Workload           string       `json:"workload"`
	NativeAnchorNS     int64        `json:"native_anchor_ns"`
	Initialization     string       `json:"initialization_version"`
	Protocol           string       `json:"selected_protocol"`
	Connections        []Connection `json:"connections"`
}
type Connection struct {
	Generation int               `json:"generation"`
	StartNS    int64             `json:"start_ns"`
	Metadata   map[string]string `json:"metadata"`
}
type FaultResult struct {
	Transaction string              `json:"transaction_id"`
	Responders  []obd.FaultResponse `json:"responders"`
}

type Report struct {
	OilResults    []OilProbeResult   `json:"oil_probe_results,omitempty"`
	FaultResults  []FaultResult      `json:"fault_results,omitempty"`
	Configuration *LiveConfiguration `json:"configuration,omitempty"`
	Version       int                `json:"report_version"`
	Kind          string             `json:"kind"`
	Source        string             `json:"source"`
	Profile       string             `json:"protocol_profile"`
	Catalog       string             `json:"catalog_version"`
	AnchorMS      int64              `json:"anchor_unix_ms"`
	DurationNS    int64              `json:"duration_ns"`
	Generation    int                `json:"generation"`
	State         string             `json:"state"`
	Vehicle       string             `json:"vehicle_identity"`
	Reference     string             `json:"reference_comparison"`
	Schedule      []Schedule         `json:"schedule"`
	Raw           []Raw              `json:"raw"`
	Transactions  []Transaction      `json:"transactions"`
	Observations  []Observation      `json:"observations"`
	Capabilities  []obd.Capability   `json:"capabilities"`
	Statistics    []Statistics       `json:"statistics"`
	Issues        []string           `json:"issues"`
}
type entry struct {
	spec     Schedule
	due      int64
	failures int
}
type Work struct {
	ID         string
	Generation int
	Key        string
	Bytes      []byte
}
type Scheduler struct {
	oilProbes                                            []obd.OilProbe
	oilIndex                                             int
	fastStreak                                           int
	faultQueries                                         []obd.FaultQuery
	faultIndex                                           int
	discovery                                            *obd.DiscoveryPass
	discoveryRequest                                     *obd.DiscoveryRequest
	discoveryDefinitions                                 map[string]obd.Definition
	discoveryComplete                                    bool
	settling                                             bool
	quietUntil, settleLimit                              int64
	stoppedRetries                                       int
	entries                                              []entry
	report                                               Report
	capabilities                                         *obd.Capabilities
	framer                                               obd.Framer
	active, drain                                        int
	deadline, drainDeadline, lastNS, nextSend            int64
	rawBytes                                             int
	live                                                 bool
	initIndex                                            int
	initSteps                                            []obd.Definition
	maxTransactions, maxRaw, maxRawRows, maxObservations int
	rawSink                                              func(Raw) error
}

func New(anchorMS int64, specs []Schedule) (*Scheduler, error) {
	return newScheduler(anchorMS, specs, false)
}
func newScheduler(anchorMS int64, specs []Schedule, live bool) (*Scheduler, error) {
	if anchorMS <= 0 || anchorMS > 253402300799999 || (!live && len(specs) == 0) || len(specs) > 16 {
		return nil, fmt.Errorf("invalid anchor or schedule size")
	}
	s := &Scheduler{active: -1, drain: -1, report: Report{Version: 1, Kind: "offline-acquisition", Source: "synthetic", Profile: obd.Profile, Catalog: obd.CatalogVersion, AnchorMS: anchorMS, Generation: 1, State: "ready", Vehicle: "unknown", Reference: "unmeasured", Schedule: append([]Schedule(nil), specs...)}}
	s.maxTransactions, s.maxRaw, s.maxRawRows, s.maxObservations = MaxTransactions, MaxRawBytes, 4096, 2048
	seen := map[string]bool{}
	for _, spec := range specs {
		lookup := obd.Lookup
		if live {
			lookup = obd.LookupLive
		}
		if _, err := lookup(spec.Key); err != nil {
			return nil, err
		}
		if seen[spec.Key] || spec.IntervalNS < Second/10 || spec.IntervalNS > 60*Second || spec.TimeoutNS < Second/10 || spec.TimeoutNS > 5*Second || spec.Priority < 0 || spec.Priority > 9 {
			return nil, fmt.Errorf("invalid schedule")
		}
		seen[spec.Key] = true
		s.entries = append(s.entries, entry{spec: spec})
	}
	s.capabilities = obd.NewCapabilities("offline-generation-1")
	return s, nil
}
func (s *Scheduler) clock(now int64) error {
	if now < s.lastNS || now < 0 || now > 24*60*60*Second {
		return fmt.Errorf("offline clock regression or 24-hour limit")
	}
	s.lastNS = now
	s.report.DurationNS = now
	return nil
}
func (s *Scheduler) issue(detail string) {
	for _, existing := range s.report.Issues {
		if existing == detail {
			return
		}
	}
	s.report.Issues = append(s.report.Issues, detail)
}

func (s *Scheduler) raw(kind, id string, now int64, data []byte) error {
	if len(data) > 65536 || s.rawBytes+len(data) > s.maxRaw || len(s.report.Raw) >= s.maxRawRows {
		s.report.State = "blocked"
		s.issue("raw_budget_exhausted")
		return fmt.Errorf("raw evidence budget exhausted")
	}
	s.rawBytes += len(data)
	seq := len(s.report.Raw) + 1
	row := Raw{Sequence: seq, Generation: s.report.Generation, Transaction: id, Kind: kind, NS: now, Bytes: append([]byte(nil), data...)}
	if s.live {
		row.SessionID = s.report.Configuration.SessionID
	}
	if s.rawSink != nil {
		copy := row
		copy.Bytes = append([]byte(nil), row.Bytes...)
		if err := s.rawSink(copy); err != nil {
			s.report.State = "blocked"
			s.issue("raw_preservation_failed")
			return err
		}
	}
	s.report.Raw = append(s.report.Raw, row)
	for i := range s.report.Transactions {
		if s.report.Transactions[i].ID == id {
			s.report.Transactions[i].RawRefs = append(s.report.Transactions[i].RawRefs, seq)
			break
		}
	}
	return nil
}
func (s *Scheduler) eligible(key string) bool {
	if s.live && obd.IsInitialization(key) {
		return s.initIndex < len(s.initSteps) && s.initSteps[s.initIndex].Key == key
	}
	if s.live && s.initIndex < len(s.initSteps) {
		return false
	}
	if key == "support" || key == "adapter_voltage" || (s.live && key == "can_status") {
		return true
	}
	for _, row := range s.capabilities.Rows() {
		if row.Key == key && (row.Observed || (row.Advertised != nil && *row.Advertised)) && (!s.live || row.Advertised == nil || *row.Advertised) {
			return true
		}
	}
	return false
}

// Poll selects one due request; oldest due wins, then priority, then catalog key.
// Each entry has one deadline, not a backlog of missed polling intervals.
func (s *Scheduler) Poll(now int64) (*Work, error) {
	return s.poll(now, false)
}

// PollRPMRecovery allows setup and the discovery needed for a fresh RPM reply.
func (s *Scheduler) PollRPMRecovery(now int64) (*Work, error) {
	return s.poll(now, true)
}

func (s *Scheduler) poll(now int64, rpmRecovery bool) (*Work, error) {
	if err := s.Tick(now); err != nil {
		return nil, err
	}
	if s.settling || s.report.State != "ready" || now < s.nextSend {
		return nil, nil
	}
	if s.oilProbeReady() {
		return s.admitOneShot(now, s.oilProbes[s.oilIndex].Key)
	}
	if s.faultQueries != nil && s.Initialized() {
		if s.FaultScanComplete() {
			return nil, nil
		}
		key := string(s.faultQueries[s.faultIndex])
		return s.admitOneShot(now, key)
	}
	if s.discovery != nil && s.Initialized() {
		if s.discoveryComplete {
			return nil, nil
		}
		request, ok := s.discovery.Next()
		if !ok {
			s.discoveryComplete = true
			return nil, nil
		}
		s.discoveryRequest = &request
		key := fmt.Sprintf("mode01_%02x", request.PID)
		if s.discoveryDefinitions == nil {
			s.discoveryDefinitions = make(map[string]obd.Definition)
		}
		s.discoveryDefinitions[key] = obd.Definition{Key: key, Command: request.Command}
		return s.admitOneShot(now, key)
	}
	selected, fast := -1, -1
	prioritizeFast := !rpmRecovery && s.live && s.report.Configuration.PollingPolicy == DiagnosticPollingPolicy
	for i, e := range s.entries {
		if rpmRecovery && e.spec.Key != "rpm" && (e.spec.Key != "support" || s.hasRecoveryDiscovery()) && !obd.IsInitialization(e.spec.Key) {
			continue
		}
		if e.due > now || !s.eligible(e.spec.Key) {
			continue
		}
		best := &selected
		if prioritizeFast && isFastDiagnosticSignal(e.spec.Key) {
			best = &fast
		}
		if *best < 0 || dueBefore(e, s.entries[*best]) {
			*best = i
		}
	}
	// Reserve up to two consecutive eligible slots for changing signals, then
	// serve the oldest due background request. Never queue catch-up traffic.
	useFast := fast >= 0 && (s.fastStreak < 2 || selected < 0)
	if useFast {
		selected = fast
	}
	if selected < 0 {
		return nil, nil
	}
	work, err := s.admit(now, selected)
	if work != nil && prioritizeFast {
		if useFast {
			s.fastStreak = min(s.fastStreak+1, 2)
		} else {
			s.fastStreak = 0
		}
	}
	return work, err
}

func isFastDiagnosticSignal(key string) bool { return key == "rpm" || key == "speed" }

func dueBefore(a, b entry) bool {
	if a.due != b.due {
		return a.due < b.due
	}
	if a.spec.Priority != b.spec.Priority {
		return a.spec.Priority < b.spec.Priority
	}
	return a.spec.Key < b.spec.Key
}

func (s *Scheduler) admitOneShot(now int64, key string) (*Work, error) {
	spec := Schedule{Key: key, IntervalNS: 60 * Second, TimeoutNS: 2 * Second}
	s.entries = append(s.entries, entry{spec: spec, due: now})
	s.report.Schedule = append(s.report.Schedule, spec)
	transactionCount := len(s.report.Transactions)
	work, err := s.admit(now, len(s.entries)-1)
	if len(s.report.Transactions) == transactionCount {
		s.entries = s.entries[:len(s.entries)-1]
		s.report.Schedule = s.report.Schedule[:len(s.report.Schedule)-1]
		delete(s.discoveryDefinitions, key)
	}
	return work, err
}

func (s *Scheduler) FaultScanComplete() bool {
	return s.faultQueries != nil && s.faultIndex == len(s.faultQueries) && s.report.State == "ready"
}

func (s *Scheduler) DiscoveryComplete() bool { return s.discoveryComplete }

func (s *Scheduler) admit(now int64, selected int) (*Work, error) {
	if len(s.report.Transactions) >= s.maxTransactions {
		s.report.State = "blocked"
		s.issue("transaction_budget_exhausted")
		return nil, fmt.Errorf("transaction budget exhausted")
	}
	d, _ := s.lookup(s.entries[selected].spec.Key)
	if s.rawBytes+len(d.Command) > s.maxRaw || len(s.report.Raw) >= s.maxRawRows {
		s.issue("raw_budget_exhausted")
		s.report.State = "blocked"
		return nil, fmt.Errorf("no evidence budget for request admission")
	}
	tx := Transaction{ID: fmt.Sprintf("tx-%04d", len(s.report.Transactions)+1), Generation: s.report.Generation, Key: d.Key, StartNS: now, Outcome: "pending"}
	s.report.Transactions = append(s.report.Transactions, tx)
	s.active = len(s.report.Transactions) - 1
	s.report.State = "writing"
	s.deadline = now + s.entries[selected].spec.TimeoutNS
	s.framer.Reset()
	if err := s.raw("requested", tx.ID, now, []byte(d.Command)); err != nil {
		s.finish(now, "resource_limit")
		s.report.State = "blocked"
		return nil, err
	}
	return &Work{tx.ID, tx.Generation, tx.Key, []byte(d.Command)}, nil
}

func (s *Scheduler) hasRecoveryDiscovery() bool {
	for i := len(s.report.Transactions) - 1; i >= 0; i-- {
		tx := s.report.Transactions[i]
		if tx.Generation != s.Generation() {
			break
		}
		if tx.Key == "support" && (tx.Outcome == "ok" || tx.Outcome == "partial") {
			return true
		}
	}
	return false
}

func (s *Scheduler) LatestRPMResult() (string, bool) {
	for i := len(s.report.Transactions) - 1; i >= 0; i-- {
		tx := s.report.Transactions[i]
		if tx.Generation != s.Generation() {
			break
		}
		if tx.Key == "rpm" && tx.EndNS != nil {
			return tx.ID, tx.Outcome == "ok"
		}
	}
	return "", false
}

// CanWrite expires queued work before the native stream accepts another byte.
func (s *Scheduler) CanWrite(now int64) (bool, error) {
	if err := s.Tick(now); err != nil {
		return false, err
	}
	if s.report.State == "blocked" {
		return false, fmt.Errorf("outbound deadline requires a fresh connection")
	}
	return s.report.State == "writing", nil
}

// Accepted represents actual stream acceptance of the next Go-owned prefix.
// Zero progress is a no-op, not a successful write or a busy retry loop.
func (s *Scheduler) Accepted(generation int, id string, now int64, n int) error {
	if generation != s.report.Generation {
		return fmt.Errorf("stale connection generation")
	}
	if err := s.clock(now); err != nil {
		return err
	}
	if s.active < 0 || s.report.State != "writing" || s.report.Transactions[s.active].ID != id {
		return fmt.Errorf("no matching write")
	}
	tx := &s.report.Transactions[s.active]
	d, _ := s.lookup(tx.Key)
	if n < 0 || n > len(d.Command)-tx.AcceptedBytes {
		return fmt.Errorf("invalid accepted count")
	}
	if n > 0 {
		if err := s.raw("accepted", id, now, []byte(d.Command[tx.AcceptedBytes:tx.AcceptedBytes+n])); err != nil {
			s.finish(now, "resource_limit")
			s.report.State = "blocked"
			return err
		}
		tx.AcceptedBytes += n
	}
	if now >= s.deadline {
		s.finish(now, "timeout")
		s.report.State = "blocked"
		return fmt.Errorf("write completed after deadline; delivery uncertain")
	}
	if tx.AcceptedBytes == len(d.Command) {
		value := now
		tx.SentNS = &value
		s.report.State = "awaiting"
		s.deadline = now + s.spec(tx.Key).TimeoutNS
	}
	return nil
}
func (s *Scheduler) spec(key string) Schedule {
	for _, e := range s.entries {
		if e.spec.Key == key {
			return e.spec
		}
	}
	panic("internal missing request")
}
func (s *Scheduler) finish(now int64, outcome string) {
	if s.active < 0 {
		return
	}
	tx := &s.report.Transactions[s.active]
	value := now
	tx.EndNS = &value
	if s.discoveryRequest != nil {
		_, _ = s.discovery.Complete(*s.discoveryRequest, nil)
		s.discoveryRequest = nil
	}
	if s.faultQueries != nil && s.faultIndex < len(s.faultQueries) && tx.Key == string(s.faultQueries[s.faultIndex]) {
		s.faultIndex++
	}
	probe, oilStep := s.oilProbeFor(tx.Key)
	if oilStep {
		s.recordOilProbe(tx, probe, outcome)
		s.oilIndex++
	}
	tx.Outcome = outcome
	for i := range s.entries {
		if s.entries[i].spec.Key != tx.Key {
			continue
		}
		e := &s.entries[i]
		if outcome == "ok" || outcome == "partial" {
			e.failures = 0
		} else {
			if e.failures < 5 {
				e.failures++
			}
			for _, row := range s.capabilities.Rows() {
				if row.Key == tx.Key {
					s.capabilities.Unavailable(row.ECU, row.Key, tx.ID)
				}
			}
		}
		delay := e.spec.IntervalNS * (int64(1) << uint(e.failures))
		cap := 30 * Second
		if e.spec.IntervalNS > cap {
			cap = e.spec.IntervalNS
		}
		if delay > cap {
			delay = cap
		}
		e.due = now + delay
		if (outcome == "ok" || outcome == "partial") && s.live {
			config := s.report.Configuration
			if config.PollingPolicy == DiagnosticPollingPolicy && isFastDiagnosticSignal(tx.Key) {
				e.due = tx.StartNS + delay
			}
			if (config.Workload == obd.FaultContextWorkload || config.Workload == obd.OilVerificationWorkload) && obd.IsSupportRequest(tx.Key) {
				// One successful bitmap read per connection. Reconnect resets
				// the deadlines and clears all advertised capabilities.
				e.due = now + config.MaximumDurationNS
			}
		}
	}
	s.active = -1
	s.nextSend = now + Second/10
	if s.live {
		s.nextSend = now + Second/2
		if s.report.Configuration.Workload == obd.OilVerificationWorkload {
			switch outcome {
			case "timeout", "protocol_error", "write_rejected", "adapter_error":
				s.report.State = "blocked"
				s.issue("oil_verification_communication_interrupted")
				return
			}
			if outcome == "no_data" && !oilStep {
				s.report.State = "blocked"
				s.issue("oil_verification_communication_interrupted")
				return
			}
			if oilStep {
				s.nextSend = now + Second
			}
			if outcome == "partial" {
				for _, status := range tx.AdapterStatus {
					if status != "SEARCHING..." {
						s.report.State = "blocked"
						s.issue("oil_verification_communication_interrupted")
						return
					}
				}
			}
		}
		if obd.IsInitialization(tx.Key) && outcome != "ok" {
			if tx.Key == "init_close" && outcome == "protocol_error" && s.report.Configuration.StartupSyncVersion == StartupSyncVersion && len(tx.AdapterStatus) == 1 && tx.AdapterStatus[0] == "STOPPED" && s.stoppedRetries < 2 {
				s.stoppedRetries++
				s.nextSend = now + Second
				s.settling = true
				s.quietUntil = now + Second
				s.settleLimit = now + 3*Second
				for i := range s.entries {
					if s.entries[i].spec.Key == "init_close" {
						s.entries[i].due = now + Second
					}
				}
				s.report.State = "ready"
				s.issue("startup_command_interrupted")
				return
			}
			s.report.State = "blocked"
			s.issue("initialization_failed")
			return
		}
	}
	s.report.State = "ready"
}
func (s *Scheduler) Tick(now int64) error {
	if err := s.clock(now); err != nil {
		return err
	}
	if s.settling {
		if now >= s.settleLimit && s.quietUntil > s.settleLimit {
			s.report.State = "blocked"
			s.issue("startup_quiet_deadline")
			return fmt.Errorf("startup stream did not become quiet")
		}
		if now < s.quietUntil {
			return nil
		}
		s.settling = false
		s.framer.Reset()
	}
	if s.report.State == "draining" && now >= s.drainDeadline {
		s.report.State = "blocked"
		s.issue("drain_deadline_requires_reconnect")
	}
	if s.active >= 0 && now >= s.deadline {
		idx := s.active
		tx := s.report.Transactions[idx]
		s.finish(now, "timeout")
		if s.live && (obd.IsInitialization(tx.Key) || s.report.Configuration.Workload == obd.OilVerificationWorkload) {
			s.report.State = "blocked"
			return nil
		}
		if tx.SentNS != nil {
			s.drain = idx
			s.report.State = "draining"
			s.drainDeadline = now + Second
		} else if tx.AcceptedBytes > 0 {
			s.report.State = "blocked"
			s.issue("partial_command_requires_reconnect")
		}
	}
	return nil
}
func (s *Scheduler) Receive(generation int, now int64, data []byte) error {
	if len(data) == 0 {
		return fmt.Errorf("empty received chunk")
	}
	if generation != s.report.Generation {
		return fmt.Errorf("stale connection generation")
	}
	if s.settling && s.active < 0 {
		return s.captureSettling(now, data)
	}
	if err := s.Tick(now); err != nil {
		return err
	}
	id := ""
	kind := "unsolicited"
	if s.active >= 0 {
		id = s.report.Transactions[s.active].ID
		kind = "received"
	} else if s.report.State == "draining" {
		id = s.report.Transactions[s.drain].ID
		kind = "late_received"
	}
	if err := s.raw(kind, id, now, data); err != nil {
		s.finish(now, "resource_limit")
		s.report.State = "blocked"
		return err
	}
	if s.report.State == "blocked" || s.report.State == "disconnected" {
		return fmt.Errorf("connection cannot admit responses")
	}
	if s.report.State == "ready" && len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if s.report.State == "ready" {
		s.report.State = "blocked"
		s.issue("unsolicited_bytes_require_reconnect")
		return fmt.Errorf("unsolicited bytes")
	}
	frames, err := s.framer.Feed(data)
	if err != nil {
		s.finish(now, "protocol_error")
		s.report.State = "blocked"
		return err
	}
	if len(frames) == 0 {
		return nil
	}
	if len(frames) != 1 || s.framer.Pending() != 0 {
		s.finish(now, "protocol_error")
		s.report.State = "blocked"
		return fmt.Errorf("unexpected additional response boundary")
	}
	if s.report.State == "draining" {
		s.framer.Reset()
		s.drain = -1
		s.report.State = "ready"
		return nil
	}
	if s.report.State != "awaiting" {
		s.finish(now, "protocol_error")
		s.report.State = "blocked"
		return fmt.Errorf("response before completed write")
	}
	tx := &s.report.Transactions[s.active]
	if probe, ok := s.oilProbeFor(tx.Key); ok {
		reply, err := probe.Parse(frames[0])
		outcome := reply.Status
		if strings.HasPrefix(outcome, "positive_") {
			outcome = "ok"
		}
		if reply.NRC == "78" {
			outcome = "protocol_error"
		}
		s.finish(now, outcome)
		return err
	}
	if s.live && obd.IsInitialization(tx.Key) {
		value, err := obd.ParseInitialization(tx.Key, frames[0])
		if err != nil {
			if tx.Key == "init_close" && s.report.Configuration.StartupSyncVersion == StartupSyncVersion && stoppedClose(frames[0]) {
				tx.AdapterStatus = []string{"STOPPED"}
				s.finish(now, "protocol_error")
				return nil
			}
			s.finish(now, "protocol_error")
			return err
		}
		tx.AdapterStatus = []string{value}
		s.initIndex++
		s.finish(now, "ok")
		return nil
	}
	if s.live && tx.Key == "can_status" {
		value, err := obd.ParseCANStatus(frames[0])
		if err != nil {
			s.finish(now, "protocol_error")
			return err
		}
		tx.AdapterStatus = []string{value}
		s.finish(now, "ok")
		return nil
	}
	if s.faultQueries != nil {
		reply, err := obd.ParseFaultReply(s.report.Profile, obd.FaultQuery(tx.Key), frames[0])
		if err != nil {
			s.finish(now, "protocol_error")
			return err
		}
		if len(reply.Responders) > 0 {
			s.report.FaultResults = append(s.report.FaultResults, FaultResult{tx.ID, reply.Responders})
		}
		s.finish(now, reply.Outcome)
		return nil
	}
	if s.discoveryRequest != nil {
		result, err := s.discovery.Complete(*s.discoveryRequest, frames[0])
		s.discoveryRequest = nil
		if err != nil {
			s.finish(now, "protocol_error")
			s.report.State = "blocked"
			return err
		}
		outcome := "unavailable"
		switch result.Outcome {
		case "reply":
			outcome = "ok"
		case "no_data", "negative_response":
			outcome = result.Outcome
		}
		s.finish(now, outcome)
		return nil
	}
	reply, err := obd.ParseProfile(s.report.Profile, tx.Key, frames[0])
	if err != nil {
		s.finish(now, "protocol_error")
		return err
	}
	tx.AdapterStatus = append([]string{}, reply.Statuses...)
	for _, failure := range reply.Failures {
		tx.AdapterStatus = append(tx.AdapterStatus, "decode_error:"+failure.ECU+":"+failure.Detail)
		if failure.ECU != "unknown" && !obd.IsSupportRequest(tx.Key) {
			s.capabilities.Unavailable(failure.ECU, tx.Key, tx.ID)
		}
	}
	hasFailedResponder := false
	outcome := "adapter_error"
	terminalStatuses := []string{}
	for _, status := range reply.Statuses {
		if status != "SEARCHING..." {
			terminalStatuses = append(terminalStatuses, status)
		}
	}
	if len(terminalStatuses) == 1 && terminalStatuses[0] == "NO DATA" {
		outcome = "no_data"
	}
	for _, response := range reply.Responses {
		if response.State == "advertised" {
			applySupport := s.capabilities.ApplySupport
			if s.live {
				switch s.report.Configuration.Workload {
				case obd.ExpandedWorkload:
					applySupport = s.capabilities.ApplyExpandedSupport
				case obd.DiagnosticRecordingWorkload:
					applySupport = s.capabilities.ApplyDiagnosticRecordingSupport
				case obd.OilVerificationWorkload:
					applySupport = s.capabilities.ApplyOilVerificationSupport
				case obd.FaultContextWorkload:
					applySupport = s.capabilities.ApplyFaultContextSupport
				}
			}
			_ = applySupport(response, tx.ID)
			outcome = "ok"
		}
		if response.State == "negative_response" {
			hasFailedResponder = true
			if !obd.IsSupportRequest(tx.Key) {
				s.capabilities.Unavailable(response.ECU, tx.Key, tx.ID)
			}
			if outcome != "ok" {
				outcome = "negative_response"
			}
		}
		if response.State == "unavailable" {
			hasFailedResponder = true
			if !obd.IsSupportRequest(tx.Key) {
				s.capabilities.Unavailable(response.ECU, tx.Key, tx.ID)
			}
			if outcome != "ok" {
				outcome = "unavailable"
			}
		}
		if response.Value != nil {
			if len(s.report.Observations) >= s.maxObservations {
				s.issue("observation_budget_exhausted")
				s.finish(now, "resource_limit")
				s.report.State = "blocked"
				return fmt.Errorf("observation budget exhausted")
			}
			d, _ := s.lookup(tx.Key)
			s.report.Observations = append(s.report.Observations, Observation{tx.ID, tx.Generation, response.ECU, d.Signal, *response.Value, d.Unit, now, s.report.AnchorMS + now/1_000_000, nil, obd.DecoderVersion})
			s.capabilities.Observe(response.ECU, tx.Key, tx.ID)
			outcome = "ok"
		}
	}
	if outcome == "ok" && (len(reply.Failures) > 0 || len(terminalStatuses) > 0 || hasFailedResponder) {
		outcome = "partial"
	}
	s.finish(now, outcome)
	return nil
}

// Reconnect is explicit. It cancels old work, discards framing and capability
// cache, and never replays a partly sent command. Clock anchors remain unchanged.
func (s *Scheduler) Reconnect(now int64) error {
	if s.discovery != nil || s.faultQueries != nil {
		return fmt.Errorf("diagnostic pass requires one connection")
	}
	if err := s.clock(now); err != nil {
		return err
	}
	s.finish(now, "cancelled")
	s.report.Generation++
	s.initIndex = 0
	s.fastStreak = 0
	s.settling = false
	s.stoppedRetries = 0
	s.report.State = "ready"
	s.drain = -1
	s.framer.Reset()
	s.nextSend = now
	s.capabilities = obd.NewCapabilities(fmt.Sprintf("offline-generation-%d", s.report.Generation))
	for i := range s.entries {
		s.entries[i].due = now
		s.entries[i].failures = 0
	}
	return nil
}
func (s *Scheduler) Stop(now int64) error {
	if err := s.clock(now); err != nil {
		return err
	}
	s.finish(now, "cancelled")
	s.report.State = "disconnected"
	s.framer.Reset()
	return nil
}

// Report owns its result; callers can inspect/export without mutating the owner.
func (s *Scheduler) Report() Report {
	r := s.report
	r.Capabilities = s.capabilities.Rows()
	r.Statistics = statistics(r)
	if r.Raw == nil {
		r.Raw = []Raw{}
	}
	if r.Transactions == nil {
		r.Transactions = []Transaction{}
	}
	if r.Observations == nil {
		r.Observations = []Observation{}
	}
	if r.Capabilities == nil {
		r.Capabilities = []obd.Capability{}
	}
	if r.Statistics == nil {
		r.Statistics = []Statistics{}
	}
	if r.Issues == nil {
		r.Issues = []string{}
	}
	for i := range r.Transactions {
		if r.Transactions[i].AdapterStatus == nil {
			r.Transactions[i].AdapterStatus = []string{}
		}
	}
	return clone(r)
}
func statistics(r Report) []Statistics {
	type group struct {
		key, ecu         string
		times, latencies []int64
	}
	groups := map[string]*group{}
	txs := map[string]Transaction{}
	for _, tx := range r.Transactions {
		txs[tx.ID] = tx
	}
	for _, o := range r.Observations {
		tx := txs[o.Transaction]
		id := tx.Key + "/" + o.ECU
		g := groups[id]
		if g == nil {
			g = &group{key: tx.Key, ecu: o.ECU}
			groups[id] = g
		}
		g.times = append(g.times, o.ReceiveNS)
		if tx.SentNS != nil {
			g.latencies = append(g.latencies, o.ReceiveNS-*tx.SentNS)
		}
	}
	var ids []string
	for id := range groups {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var result []Statistics
	for _, id := range ids {
		g := groups[id]
		gap := g.times[0]
		for i := 1; i < len(g.times); i++ {
			if delta := g.times[i] - g.times[i-1]; delta > gap {
				gap = delta
			}
		}
		if tail := r.DurationNS - g.times[len(g.times)-1]; tail > gap {
			gap = tail
		}
		sort.Slice(g.latencies, func(i, j int) bool { return g.latencies[i] < g.latencies[j] })
		rate := 0.0
		if r.DurationNS > 0 {
			rate = float64(len(g.times)) * float64(Second) / float64(r.DurationNS)
		}
		min, p95 := int64(0), int64(0)
		if len(g.latencies) > 0 {
			min = g.latencies[0]
			p95 = g.latencies[int(math.Ceil(.95*float64(len(g.latencies))))-1]
		}
		result = append(result, Statistics{g.key, g.ecu, len(g.times), rate, gap, min, p95})
	}
	return result
}
