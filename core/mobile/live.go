package mobile

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"vehicleflightrecorder.local/core/acquisition"
	"vehicleflightrecorder.local/core/incidents"
	"vehicleflightrecorder.local/core/obd"
	"vehicleflightrecorder.local/core/recorder"
	"vehicleflightrecorder.local/core/telemetry"
)

const liveLimitNS int64 = 600 * acquisition.Second
const handoffLimitNS int64 = 15 * acquisition.Second

type liveOptions struct {
	Origin          string `json:"origin"`
	OperatingState  string `json:"operating_state"`
	Workload        string `json:"workload"`
	ReferenceNote   string `json:"reference_note"`
	ProtocolProfile string `json:"protocol_profile,omitempty"`
	StartOrigin     string `json:"start_origin,omitempty"`
	ResumedFrom     string `json:"resumed_from_session_id,omitempty"`
	PolicyVersion   string `json:"policy_version,omitempty"`
}

// LiveRecorder serializes Go admission/storage. Its caller supplies native
// continuous-clock nanoseconds; no UI refresh, Go ticker or mock clock polls a car.
// No public API accepts an arbitrary command string or manufacturer pack request.
type LiveRecorder struct {
	endReason                                                string
	mu                                                       sync.Mutex
	core                                                     *recorder.Recorder
	scheduler                                                *acquisition.Scheduler
	options                                                  liveOptions
	path                                                     string
	limitNS, baseNS, anchorMS, elapsed, lastOffset, lastTick int64
	pending                                                  []byte
	rpmRecovery                                              bool
	observationCursor, marks, resyncs                        int
	connected, ready, connectedOnce, reconnectNeeded, failed bool
	failure                                                  string
	cached                                                   map[string]acquisition.Observation
}

func NewLiveRecorder(root, options string, wallMS, nativeNS int64) (result *LiveRecorder, err error) {
	defer wrapFailure("NewLiveRecorder", &err)
	var config liveOptions
	if !filepath.IsAbs(root) || wallMS <= 0 || nativeNS < 0 {
		return nil, fault("invalid_input", "NewLiveRecorder", fmt.Errorf("absolute root and valid clocks required"))
	}
	if err = decodeDocument([]byte(options), &config); err != nil {
		return nil, err
	}
	if len(config.ReferenceNote) > 512 {
		return nil, fmt.Errorf("reference note exceeds 512 bytes")
	}
	if config.StartOrigin == "" {
		config.StartOrigin = "manual"
	}
	if config.StartOrigin != "manual" && config.StartOrigin != "automatic" && config.StartOrigin != "activity_probe" {
		return nil, fmt.Errorf("invalid live start origin")
	}
	if config.StartOrigin != "manual" && (config.PolicyVersion != "rpm-activity-1" || config.OperatingState != "unknown" || (config.StartOrigin == "automatic" && config.Workload != "combined") || (config.StartOrigin == "activity_probe" && config.Workload != "rpm_only")) {
		return nil, fmt.Errorf("invalid automatic policy configuration")
	}
	if config.StartOrigin == "manual" && config.PolicyVersion != "" {
		return nil, fmt.Errorf("manual session cannot declare automatic policy")
	}
	regular := config.Workload == "combined" || config.Workload == "rpm_only" || config.Workload == "coolant_only" || config.Workload == "voltage_only" || config.Workload == obd.ExpandedWorkload || config.Workload == obd.DiscoveryWorkload || config.Workload == obd.DiagnosticRecordingWorkload || config.Workload == obd.FaultScanWorkload || config.Workload == obd.FaultContextWorkload || config.Workload == obd.OilVerificationWorkload
	if config.ProtocolProfile != "" && (!regular || (config.ProtocolProfile != obd.Profile && config.ProtocolProfile != obd.CAN29Profile)) {
		return nil, fmt.Errorf("explicit profile requires a regular workload and a supported fixed profile")
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return nil, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	id := "live-" + hex.EncodeToString(nonce[:])
	profile, catalog, protocol, selectedProtocol := "generic-obd-can11-500", obd.LiveCatalogVersion, obd.Profile, "ISO15765-4-CAN11-500"
	can29 := config.Workload == obd.CAN29Workload || config.ProtocolProfile == obd.CAN29Profile
	diagnostic := config.Workload == obd.DiagnosticWorkload || config.Workload == obd.CAN29Workload
	if can29 {
		profile, catalog, protocol, selectedProtocol = "generic-obd-can29-500", obd.CAN29Catalog, obd.CAN29Profile, "ISO15765-4-CAN29-500"
	}
	if config.Workload == obd.OilVerificationWorkload && (!can29 || config.StartOrigin != "manual" || config.OperatingState == "unknown") {
		return nil, fmt.Errorf("oil verification requires manual parked CAN29 capture")
	}
	limit := liveLimitNS
	if config.Workload == obd.OilVerificationWorkload {
		limit = 75 * acquisition.Second
	}
	if config.StartOrigin == "automatic" {
		limit = 1800 * acquisition.Second
	}
	if config.StartOrigin == "activity_probe" {
		limit = 300 * acquisition.Second
	}
	if config.Workload == obd.HandoffWorkload {
		profile, catalog, protocol, selectedProtocol = obd.HandoffProfile, obd.HandoffCatalog, obd.HandoffProfile, "unmodified-adapter-state"
		limit = handoffLimitNS
	}
	metadata := telemetry.Session{SchemaVersion: 2, SessionID: id, Source: "obd-live", ProfileID: profile, VehiclePackVersion: "none", StartTimeUnixMS: wallMS, State: "recording", Live: &telemetry.LiveMetadata{Origin: config.Origin, OperatingState: config.OperatingState, Workload: config.Workload, NativeAnchorNS: nativeNS, Catalog: catalog, Protocol: protocol, ReportFile: "capability.json", StartOrigin: config.StartOrigin, PolicyVersion: config.PolicyVersion, ResumedFrom: config.ResumedFrom}}
	if err = metadata.Validate(); err != nil {
		return nil, err
	}
	interval := 60 * acquisition.Second
	initialization := obd.InitializationVersion
	if can29 {
		initialization = obd.CAN29RuntimeInitializationVersion
	}
	if diagnostic {
		interval = 15 * acquisition.Second
		initialization = obd.DiagnosticInitializationVersion
		if can29 {
			initialization = obd.CAN29InitializationVersion
		}
	}
	specs := []acquisition.Schedule{{Key: "support", IntervalNS: interval, TimeoutNS: 2 * acquisition.Second, Priority: 0}}
	for _, spec := range []acquisition.Schedule{{Key: "rpm", IntervalNS: 2 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 1}, {Key: "coolant", IntervalNS: 5 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 2}, {Key: "adapter_voltage", IntervalNS: 5 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 3}} {
		if config.Workload == "combined" || config.Workload == obd.ExpandedWorkload || config.Workload == obd.DiagnosticRecordingWorkload || diagnostic || (config.Workload == "rpm_only" && spec.Key == "rpm") || (config.Workload == "coolant_only" && spec.Key == "coolant") || (config.Workload == "voltage_only" && spec.Key == "adapter_voltage") {
			specs = append(specs, spec)
		}
	}
	if config.Workload == obd.ExpandedWorkload {
		for _, reading := range []struct {
			key      string
			seconds  int64
			priority int
		}{
			{"support20", 60, 0}, {"support40", 60, 0}, {"speed", 2, 4},
			{"short_trim_bank1", 10, 5}, {"long_trim_bank1", 10, 5},
			{"short_trim_bank2", 10, 5}, {"long_trim_bank2", 10, 5},
			{"oil_temperature", 15, 6}, {"fuel_rate", 5, 5},
		} {
			specs = append(specs, acquisition.Schedule{Key: reading.key, IntervalNS: reading.seconds * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: reading.priority})
		}
	}
	if config.Workload == obd.DiagnosticRecordingWorkload {
		for _, reading := range []struct {
			key      string
			seconds  int64
			priority int
		}{
			{"support20", 60, 0}, {"speed", 3, 4}, {"calculated_load", 5, 5},
			{"manifold_pressure", 5, 5}, {"throttle_position", 5, 5}, {"fuel_rail_pressure", 5, 5},
			{"short_trim_bank1", 10, 6}, {"long_trim_bank1", 15, 6},
			{"short_trim_bank2", 10, 6}, {"long_trim_bank2", 15, 6},
			{"intake_temperature", 15, 7},
		} {
			specs = append(specs, acquisition.Schedule{Key: reading.key, IntervalNS: reading.seconds * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: reading.priority})
		}
	}
	if config.Workload == obd.OilVerificationWorkload {
		specs = append(specs,
			acquisition.Schedule{Key: "support20", IntervalNS: 60 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 0},
			acquisition.Schedule{Key: "support40", IntervalNS: 60 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 0},
			acquisition.Schedule{Key: "rpm", IntervalNS: 5 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 1},
			acquisition.Schedule{Key: "oil_temperature", IntervalNS: 10 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 2},
			acquisition.Schedule{Key: "coolant", IntervalNS: 15 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 3},
			acquisition.Schedule{Key: "intake_temperature", IntervalNS: 15 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 4},
			acquisition.Schedule{Key: "adapter_voltage", IntervalNS: 30 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 5},
		)
	}
	if config.Workload == obd.FaultContextWorkload {
		specs = specs[:1]
		for _, reading := range []struct {
			key      string
			seconds  int64
			priority int
		}{
			{"support20", 60, 0},
			{"rpm", 3, 1}, {"speed", 3, 2},
			{"calculated_load", 4, 3}, {"throttle_position", 4, 4}, {"fuel_rail_pressure", 4, 5},
			{"coolant", 15, 6}, {"adapter_voltage", 30, 7},
		} {
			specs = append(specs, acquisition.Schedule{Key: reading.key, IntervalNS: reading.seconds * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: reading.priority})
		}
	}
	if diagnostic {
		specs = append(specs, acquisition.Schedule{Key: "can_status", IntervalNS: 15 * acquisition.Second, TimeoutNS: 2 * acquisition.Second, Priority: 4})
	}
	// Voltage-only testing does not query an ECU merely to measure the adapter.
	if config.Workload == "voltage_only" {
		specs = specs[1:]
	}
	if config.Workload == obd.DiscoveryWorkload || config.Workload == obd.FaultScanWorkload {
		specs = nil
	}
	if config.Workload == obd.HandoffWorkload {
		specs = nil
		initialization = obd.HandoffInitializationVersion
	}
	pollingPolicy := ""
	if config.Workload == obd.DiagnosticRecordingWorkload {
		pollingPolicy = acquisition.DiagnosticPollingPolicy
	}
	engine, err := acquisition.NewLive(wallMS, specs, acquisition.LiveConfiguration{SessionID: id, Origin: config.Origin, OperatingState: config.OperatingState, Workload: config.Workload, PollingPolicy: pollingPolicy, NativeAnchorNS: nativeNS, Initialization: initialization, Protocol: selectedProtocol, AppVersion: "0.1.0", BridgeVersion: BridgeVersion(), ReferenceNote: config.ReferenceNote, SensorRefresh: "unknown", EnhancedPack: "none", MaximumDurationNS: limit, MinimumAdmissionNS: acquisition.Second / 2, StartupSyncVersion: func() string {
		if config.StartOrigin != "manual" {
			return acquisition.StartupSyncVersion
		}
		return ""
	}(), StartOrigin: func() string {
		if config.StartOrigin == "manual" {
			return ""
		}
		return config.StartOrigin
	}(), PolicyVersion: config.PolicyVersion, Connections: []acquisition.Connection{}})
	if err != nil {
		return nil, err
	}
	core, err := recorder.New(60 * time.Second)
	if err != nil {
		return nil, err
	}
	if err = core.ConfigureIncidents(incidents.Config{Availability: "manual_only", Provenance: "manual-physical-capture-1", PreWindowMS: 60000, PostWindowMS: 120000, MaxSilenceMS: 15000}); err != nil {
		return nil, err
	}
	path := filepath.Join(root, id)
	if err = core.Start(path, metadata); err != nil {
		return nil, err
	}
	l := &LiveRecorder{limitNS: limit, core: core, scheduler: engine, options: config, path: path, baseNS: nativeNS, anchorMS: wallMS, cached: map[string]acquisition.Observation{}}
	engine.SetRawSink(core.AppendTransport)
	if err = l.checkpoint(); err != nil {
		core.Close()
		return nil, err
	}
	return l, nil
}

func (l *LiveRecorder) clock(nativeNS int64) (int64, error) {
	if nativeNS < l.baseNS || nativeNS-l.baseNS < l.elapsed {
		return 0, fmt.Errorf("native clock regression")
	}
	ns := nativeNS - l.baseNS
	if ns > 24*60*60*acquisition.Second {
		return 0, fmt.Errorf("live clock exceeds 24-hour bound")
	}
	l.elapsed = ns
	return ns, nil
}
func (l *LiveRecorder) event(kind, severity string, attributes any) error {
	data, err := json.Marshal(attributes)
	if err != nil {
		return err
	}
	return l.core.Append(telemetry.Record{Event: &telemetry.Event{SchemaVersion: 2, SessionID: l.core.Session().SessionID, Source: "obd-live", TimestampUnixMS: l.anchorMS + l.elapsed/1_000_000, EventType: kind, Severity: severity, Attributes: data}})
}
func (l *LiveRecorder) checkpoint() error {
	r := l.scheduler.Report()
	// The selected protocol is independently validated by init_protocol_check;
	// observed ECU support/values are separate from adapter selection.
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if len(b) > 16<<20 {
		return fmt.Errorf("live capability report exceeds 16 MiB")
	}
	file, err := os.CreateTemp(l.path, ".capability-*")
	if err != nil {
		return err
	}
	name := file.Name()
	defer os.Remove(name)
	if err = file.Chmod(0600); err == nil {
		data := append(b, '\n')
		var n int
		n, err = file.Write(data)
		if err == nil && n != len(data) {
			err = io.ErrShortWrite
		}
	}
	if err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return os.Rename(name, filepath.Join(l.path, "capability.json"))
}
func (l *LiveRecorder) fail(err error) error {
	l.failed = true
	l.failure = err.Error()
	l.reconnectNeeded = false
	l.core.Close()
	return err
}
func (l *LiveRecorder) consume() error {
	for _, o := range l.scheduler.ObservationsSince(l.observationCursor) {
		tx, ok := l.scheduler.TransactionFor(o.Transaction)
		if !ok || tx.SentNS == nil {
			return fmt.Errorf("observation transaction missing")
		}
		value := telemetry.Observation{SchemaVersion: 2, TimestampUnixMS: o.MappedMS, SessionID: l.core.Session().SessionID, SignalID: o.Signal, Source: "obd-live", Value: o.Value, Unit: o.Unit, Quality: "valid", Module: o.ECU, Bus: "HS-CAN", DecoderVersion: o.Decoder, VehiclePackVersion: "none", Provenance: &telemetry.Provenance{Transaction: o.Transaction, Generation: o.Generation, RawRefs: append([]int(nil), tx.RawRefs...), StartNS: tx.StartNS, SentNS: *tx.SentNS, ReceiveNS: o.ReceiveNS}}
		if err := l.core.Append(telemetry.Record{Observation: &value}); err != nil {
			return err
		}
		l.cached[o.Signal+"/"+o.ECU] = o
		l.observationCursor++
	}
	return nil
}
func (l *LiveRecorder) Connected(metadata string, nativeNS int64) (generation int64, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveConnected", &err)
	if l.failed || l.core.State() != "recording" || l.connected || ((l.options.Workload == obd.HandoffWorkload || l.options.Workload == obd.DiscoveryWorkload || l.options.Workload == obd.FaultScanWorkload) && l.connectedOnce) {
		return 0, fmt.Errorf("session cannot accept a connection")
	}
	now, err := l.clock(nativeNS)
	if err != nil {
		return 0, err
	}
	var attrs map[string]string
	if err = decodeDocument([]byte(metadata), &attrs); err != nil {
		return 0, err
	}
	if len(attrs) > 16 || attrs["protocol"] != "com.obdlink" {
		return 0, fmt.Errorf("invalid live adapter metadata")
	}
	for k, v := range attrs {
		if len(k) > 64 || len(v) > 512 {
			return 0, fmt.Errorf("adapter metadata budget")
		}
	}
	if l.scheduler.Generation() >= 16 {
		return 0, l.fail(fmt.Errorf("session generation budget exhausted"))
	}
	if l.connectedOnce {
		if err = l.scheduler.Reconnect(now); err != nil {
			return 0, err
		}
	}
	l.connected = true
	l.ready = false
	l.connectedOnce = true
	l.reconnectNeeded = false
	l.failure = ""
	l.pending = nil
	l.cached = map[string]acquisition.Observation{}
	if err = l.scheduler.AddConnection(now, attrs); err != nil {
		return 0, err
	}
	if err = l.checkpoint(); err != nil {
		return 0, l.fail(err)
	}
	if err = l.event("adapter_session_created", "info", map[string]any{"generation": l.scheduler.Generation(), "streams": "opening"}); err != nil {
		return 0, l.fail(err)
	}
	return int64(l.scheduler.Generation()), nil
}
func (l *LiveRecorder) Disconnected(generation, nativeNS int64, reason string) (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveDisconnected", &err)
	if l.core.State() != "recording" || !l.connected {
		return nil
	}
	if generation != int64(l.scheduler.Generation()) {
		return fmt.Errorf("stale live generation")
	}
	now, err := l.clock(nativeNS)
	if err != nil {
		return err
	}
	l.connected = false
	l.ready = false
	l.pending = nil
	if err = l.scheduler.Stop(now); err != nil {
		return l.fail(err)
	}
	if err = l.checkpoint(); err != nil {
		return l.fail(err)
	}
	if err = l.event("transport_disconnected", "warning", map[string]any{"generation": generation, "reason": reason}); err != nil {
		return err
	}
	if l.options.Workload == obd.OilVerificationWorkload {
		return l.stop("oil_verification_communication_interrupted")
	}
	if l.options.Workload == obd.HandoffWorkload {
		return l.stop("handoff_transport_lost")
	}
	if l.options.Workload == obd.DiscoveryWorkload {
		return l.stop("pid_discovery_transport_lost")
	}
	if l.options.Workload == obd.FaultScanWorkload {
		return l.stop("fault_scan_transport_lost")
	}
	return nil
}
func (l *LiveRecorder) NextCommand(nativeNS, wallMS int64) (data []byte, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveNextCommand", &err)
	if l.failed {
		return nil, fmt.Errorf("live session failed: %s", l.failure)
	}
	if l.reconnectNeeded {
		return nil, fmt.Errorf("%s", l.failure)
	}
	if l.core.State() != "recording" {
		return nil, nil
	}
	now, err := l.clock(nativeNS)
	if err != nil {
		return nil, l.fail(err)
	}
	if wallMS > 0 {
		offset := wallMS - (l.anchorMS + now/1_000_000)
		if delta := offset - l.lastOffset; delta > 1000 || delta < -1000 {
			l.lastOffset = offset
			if err = l.event("wall_clock_adjusted", "warning", map[string]any{"observed_unix_ms": wallMS, "offset_ms": offset, "canonical_mapping": "unchanged"}); err != nil {
				return nil, l.fail(err)
			}
		}
	}
	if l.lastTick > 0 && now-l.lastTick > 3*acquisition.Second {
		if err = l.event("acquisition_pause_observed", "warning", map[string]any{"from_ns": l.lastTick, "to_ns": now, "cause": "unknown_native_scheduling_gap"}); err != nil {
			return nil, l.fail(err)
		}
	}
	l.lastTick = now
	if now >= l.limitNS {
		reason := "stationary_test_duration_limit"
		if l.options.Workload == obd.HandoffWorkload {
			reason = "handoff_duration_limit"
		}
		if l.options.StartOrigin == "automatic" {
			reason = "controlled_recording_duration_limit"
		}
		if l.options.StartOrigin == "activity_probe" {
			reason = "activity_probe_duration_limit"
		}
		if err = l.stop(reason); err != nil {
			return nil, err
		}
		return nil, nil
	}
	if !l.connected || !l.ready {
		return nil, nil
	}
	poll := l.scheduler.Poll
	if l.rpmRecovery {
		poll = l.scheduler.PollRPMRecovery
	}
	work, pollErr := poll(now)
	if l.scheduler.State() == "blocked" {
		l.pending = nil
		l.resyncs++
		report := l.scheduler.Report()
		resource := false
		for _, issue := range report.Issues {
			if issue == "raw_budget_exhausted" || issue == "raw_preservation_failed" || issue == "transaction_budget_exhausted" || issue == "observation_budget_exhausted" {
				resource = true
			}
		}
		if err = l.checkpoint(); err != nil {
			return nil, l.fail(err)
		}
		if l.options.Workload == obd.OilVerificationWorkload && !resource {
			return nil, l.stop("oil_verification_communication_interrupted")
		}
		if l.options.Workload == obd.FaultScanWorkload && !resource {
			return nil, l.stop("fault_scan_synchronization_lost")
		}
		if l.options.Workload == obd.DiscoveryWorkload && !resource {
			return nil, l.stop("pid_discovery_synchronization_lost")
		}
		if l.options.Workload == obd.HandoffWorkload && !resource {
			return nil, l.stop("handoff_readback_unavailable")
		}
		if resource {
			return nil, l.fail(fmt.Errorf("acquisition evidence budget exhausted; originals preserved"))
		}
		if l.resyncs > 3 {
			return nil, l.fail(fmt.Errorf("adapter synchronization retries exhausted; originals preserved"))
		}
		l.reconnectNeeded = true
		l.failure = "Fresh connection required after acquisition synchronization failure"
		return nil, fmt.Errorf("%s", l.failure)
	}
	if pollErr != nil {
		return nil, l.fail(pollErr)
	}
	if l.scheduler.FaultScanComplete() {
		return nil, l.stop("fault_scan_completed")
	}
	if l.scheduler.DiscoveryComplete() {
		return nil, l.stop("pid_discovery_completed")
	}
	if work == nil {
		return nil, nil
	}
	l.pending = append([]byte(nil), work.Bytes...)
	if err = l.checkpoint(); err != nil {
		return nil, l.fail(err)
	}
	return append([]byte(nil), work.Bytes...), nil
}

// NextCommandBase64 avoids gomobile's nullable NSData/NSError import: Swift
// treats nil bytes as a throwing-method failure even when Go means no work.
// Empty string means idle; nonempty text encodes the exact Go-owned command.
func (l *LiveRecorder) NextCommandBase64(nativeNS, wallMS int64) (string, error) {
	data, err := l.NextCommand(nativeNS, wallMS)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(data), nil
}

// CanWrite is called on the native transport executor before flushing pending bytes.
func (l *LiveRecorder) CanWrite(generation, nativeNS int64) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.connected || !l.ready || l.failed || generation != int64(l.scheduler.Generation()) {
		return false, fmt.Errorf("inactive/stale live write")
	}
	if len(l.pending) == 0 {
		return false, nil
	}
	now, err := l.clock(nativeNS)
	if err != nil {
		return false, l.fail(err)
	}
	allowed, err := l.scheduler.CanWrite(now)
	if !allowed {
		l.pending = nil
		if checkpointErr := l.checkpoint(); checkpointErr != nil {
			return false, l.fail(checkpointErr)
		}
	}
	return allowed, err
}

func (l *LiveRecorder) Accepted(generation, nativeNS int64, data []byte) (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveAccepted", &err)
	if !l.connected || l.failed || generation != int64(l.scheduler.Generation()) {
		return fmt.Errorf("inactive/stale live write")
	}
	now, err := l.clock(nativeNS)
	if err != nil {
		return err
	}
	if len(data) == 0 || !bytes.HasPrefix(l.pending, data) {
		return fmt.Errorf("accepted bytes differ from Go request")
	}
	// Resolve the sole active transaction from its immutable request identity.
	report := l.scheduler.Report()
	if len(report.Transactions) == 0 {
		return fmt.Errorf("no active transaction")
	}
	tx := report.Transactions[len(report.Transactions)-1]
	err = l.scheduler.Accepted(int(generation), tx.ID, now, len(data))
	l.pending = l.pending[len(data):]
	if e := l.checkpoint(); e != nil {
		return l.fail(e)
	}
	return err
}
func (l *LiveRecorder) Receive(generation, nativeNS int64, data []byte) (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveReceive", &err)
	if !l.connected || l.failed || generation != int64(l.scheduler.Generation()) {
		return fmt.Errorf("inactive/stale live receive")
	}
	now, err := l.clock(nativeNS)
	if err != nil {
		return err
	}
	parseErr := l.scheduler.Receive(int(generation), now, data)
	if err = l.checkpoint(); err != nil {
		return l.fail(err)
	}
	if err = l.consume(); err != nil {
		return l.fail(err)
	}
	if parseErr != nil && l.scheduler.State() != "blocked" {
		if err = l.event("acquisition_response_error", "warning", map[string]any{"generation": generation, "detail": parseErr.Error()}); err != nil {
			return l.fail(err)
		}
	}
	if l.options.Workload == obd.HandoffWorkload && l.scheduler.Initialized() {
		return l.stop("handoff_readbacks_captured")
	}
	// Complete malformed replies retain failed outcomes and back off; unrelated
	// requests continue. Synchronization faults are handled by the owner tick.
	return nil
}

// NativeEvent records stream readiness/errors without admitting an adapter command.
func (l *LiveRecorder) NativeEvent(generation, nativeNS int64, kind, detail string) (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveNativeEvent", &err)
	if l.core.State() != "recording" || l.failed {
		return nil
	}
	if !l.connected || generation != int64(l.scheduler.Generation()) {
		return fmt.Errorf("stale native event")
	}
	if len(detail) > 512 {
		return fmt.Errorf("native detail exceeds budget")
	}
	if _, err = l.clock(nativeNS); err != nil {
		return err
	}
	switch kind {
	case "streams_ready":
		if l.ready {
			return nil
		}
		l.ready = true
		if err = l.scheduler.BeginStartup(l.elapsed); err != nil {
			return l.fail(err)
		}
		return l.event("transport_connected", "info", map[string]any{"generation": generation, "scope": "adapter_streams_only", "initialization": "pending"})
	case "error":
		if err = l.event("native_transport_error", "warning", map[string]any{"generation": generation, "detail": detail}); err != nil {
			return err
		}
		if l.options.Workload == obd.OilVerificationWorkload {
			return l.stop("oil_verification_communication_interrupted")
		}
		return nil
	default:
		return fmt.Errorf("unknown native event")
	}
}
func (l *LiveRecorder) Lifecycle(phase string, nativeNS int64) (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveLifecycle", &err)
	if l.core.State() != "recording" {
		return nil
	}
	if phase != "foreground" && phase != "background" && phase != "inactive" {
		return fmt.Errorf("unknown phase")
	}
	if _, err = l.clock(nativeNS); err != nil {
		return err
	}
	return l.event("native_"+phase, "info", map[string]any{"execution_continuity": "unverified"})
}
func (l *LiveRecorder) Mark(label string, nativeNS int64) (id string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveMark", &err)
	if l.options.Workload == obd.HandoffWorkload || l.options.Workload == obd.DiscoveryWorkload || l.options.Workload == obd.FaultScanWorkload || l.failed || l.core.State() != "recording" || l.marks >= maxManualMarks {
		return "", fmt.Errorf("manual marking unavailable")
	}
	if _, err = l.clock(nativeNS); err != nil {
		return "", err
	}
	id, err = l.core.MarkIncident(label, l.anchorMS+l.elapsed/1_000_000)
	if err == nil {
		l.marks++
	}
	return
}
func (l *LiveRecorder) stop(reason string) error {
	if err := l.scheduler.Stop(l.elapsed); err != nil {
		return l.fail(err)
	}
	l.pending = nil
	l.connected = false
	l.ready = false
	if err := l.checkpoint(); err != nil {
		return l.fail(err)
	}
	kind := "stationary_acquisition_ended"
	if l.options.StartOrigin == "automatic" {
		kind = "automatic_acquisition_ended"
	}
	if l.options.StartOrigin == "activity_probe" {
		kind = "activity_probe_ended"
	}
	if err := l.event(kind, "info", map[string]any{"reason": reason}); err != nil {
		return l.fail(err)
	}
	if err := l.core.Stop(l.anchorMS + l.elapsed/1_000_000); err != nil {
		return l.fail(err)
	}
	l.endReason = reason
	return nil
}
func (l *LiveRecorder) Stop(nativeNS int64) error {
	return l.stopAt(nativeNS, "manual")
}
func (l *LiveRecorder) stopAt(nativeNS int64, reason string) (err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	defer wrapFailure("LiveStop", &err)
	if l.core.State() == "complete" {
		return nil
	}
	if l.failed {
		return fmt.Errorf("failed session remains incomplete; preserve Files evidence")
	}
	if _, err = l.clock(nativeNS); err != nil {
		return err
	}
	return l.stop(reason)
}
func (l *LiveRecorder) Path() string { return l.path }
func (l *LiveRecorder) RequiresReconnect() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reconnectNeeded && !l.failed
}
func (l *LiveRecorder) Snapshot() (result string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	state := l.scheduler.State()
	if !l.connected {
		state = "waiting_for_adapter"
	}
	if l.connected && !l.scheduler.Initialized() {
		state = "initializing"
	}
	if l.failed {
		state = "failed"
	}
	if l.core.State() == "complete" {
		state = "complete"
	}
	readings := []map[string]any{}
	keys := []string{}
	for key := range l.cached {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	lookup := obd.Lookup
	if l.options.Workload == obd.OilVerificationWorkload {
		lookup = obd.LookupLive
	}
	for _, key := range keys {
		o := l.cached[key]
		quality := "valid"
		if !l.connected && l.core.State() == "recording" {
			quality = "unavailable"
		}
		for _, row := range l.scheduler.CapabilityRows() {
			d, e := lookup(row.Key)
			if e == nil && d.Signal == o.Signal && row.ECU == o.ECU && row.State == "unavailable" {
				quality = "unavailable"
			}
		}
		if quality == "valid" && l.elapsed-o.ReceiveNS > 15*acquisition.Second {
			quality = "stale"
		}
		readings = append(readings, map[string]any{"signal_id": o.Signal, "ecu": o.ECU, "value": o.Value, "unit": o.Unit, "quality": quality, "age_ms": (l.elapsed - o.ReceiveNS) / 1_000_000, "generation": o.Generation})
	}
	capabilities := l.scheduler.CapabilityRows()
	session := l.core.Session()
	var faultScan any
	if l.options.Workload == obd.FaultScanWorkload {
		report := l.scheduler.Report()
		faultScan = map[string]any{"transactions": report.Transactions, "results": report.FaultResults}
	}
	var oilResponseHex string
	if l.options.Workload == obd.OilVerificationWorkload {
		report := l.scheduler.Report()
		for i := len(report.Transactions) - 1; i >= 0; i-- {
			tx := report.Transactions[i]
			if obd.IsInitialization(tx.Key) {
				break
			}
			var response []byte
			for _, ref := range tx.RawRefs {
				row := report.Raw[ref-1]
				if row.Kind == "received" {
					response = append(response, row.Bytes...)
				}
			}
			if len(response) > 0 {
				if len(response) > 256 {
					response = response[:256]
				}
				oilResponseHex = hex.EncodeToString(response)
				break
			}
		}
	}
	b, _ := json.Marshal(map[string]any{"oil_response_hex": oilResponseHex, "protocol_profile": session.Live.Protocol, "state": state, "workload": l.options.Workload, "end_reason": l.endReason, "fault_scan": faultScan, "session": session, "elapsed_ms": l.elapsed / 1_000_000, "maximum_duration_ms": l.limitNS / 1_000_000, "generation": l.scheduler.Generation(), "readings": readings, "capabilities": capabilities, "initialized": l.scheduler.Initialized(), "discovery": l.scheduler.DiscoverySummary(l.elapsed), "adapter_state": l.scheduler.AdapterStateReadback(), "incidents": l.core.Incidents(), "error": l.failure, "requires_reconnect": l.reconnectNeeded, "start_origin": l.options.StartOrigin, "source": "obd-live"})
	return string(b)
}
