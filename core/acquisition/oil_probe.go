package acquisition

import "vehicleflightrecorder.local/core/obd"

type OilProbeResult struct {
	Transaction string `json:"transaction_id"`
	DID         string `json:"did"`
	RequestCAN  string `json:"request_can"`
	RequestHex  string `json:"request_hex"`
	ReceivedMS  *int64 `json:"received_unix_ms"`
	LatencyNS   *int64 `json:"response_latency_ns"`
	Confidence  string `json:"confidence"`
	obd.OilReply
}

func (s *Scheduler) oilProbeReady() bool {
	if len(s.oilProbes) == 0 || s.oilIndex >= len(s.oilProbes) || !s.Initialized() {
		return false
	}
	if s.oilIndex > 0 {
		return true
	}
	for i := len(s.report.Transactions) - 1; i >= 0; i-- {
		tx := s.report.Transactions[i]
		if tx.Key != "rpm" {
			continue
		}
		if tx.Outcome != "ok" || tx.EndNS == nil || s.lastNS-*tx.EndNS > 5*Second {
			return false
		}
		first, second := false, false
		for _, row := range s.report.Observations {
			if row.Transaction != tx.ID {
				continue
			}
			if row.Value != 0 {
				return false
			}
			first = first || row.ECU == "18DAF110"
			second = second || row.ECU == "18DAF117"
		}
		return first && second
	}
	return false
}

func (s *Scheduler) oilProbeFor(key string) (obd.OilProbe, bool) {
	for _, probe := range s.oilProbes {
		if probe.Key == key {
			return probe, true
		}
	}
	return obd.OilProbe{}, false
}

func (s *Scheduler) recordOilProbe(tx *Transaction, probe obd.OilProbe, outcome string) {
	if probe.DID == "" {
		return
	}
	row := OilProbeResult{
		Transaction: tx.ID, DID: probe.DID, RequestCAN: probe.Target,
		RequestHex: probe.Command[:6], Confidence: "experimental",
		OilReply: obd.OilReply{Status: outcome},
	}
	var frame []byte
	var receivedNS int64
	for _, ref := range tx.RawRefs {
		raw := s.report.Raw[ref-1]
		if raw.Kind == "received" {
			frame = append(frame, raw.Bytes...)
			receivedNS = raw.NS
		}
	}
	if len(frame) > 0 && tx.SentNS != nil {
		ms, latency := s.report.AnchorMS+receivedNS/1_000_000, receivedNS-*tx.SentNS
		row.ReceivedMS, row.LatencyNS = &ms, &latency
		row.OilReply, _ = probe.Parse(frame)
	}
	s.report.OilResults = append(s.report.OilResults, row)
}
