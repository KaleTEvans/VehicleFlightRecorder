// Live schema integration fixture. All bytes are scripted in-process; no I/O
// transport is opened and exported origin is always scripted-fixture.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"vehicleflightrecorder.local/core/mobile"
	"vehicleflightrecorder.local/core/obd"
)

func main() {
	if e := run(); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
func run() error {
	output := flag.String("output", "", "new session parent directory")
	scenario := flag.String("scenario", "healthy", "healthy, reconnect, malformed, unsupported, timeout, no_data, recovery")
	workload := flag.String("workload", "combined", "combined, standard_expanded, oil_level_verification, rpm_only, coolant_only, voltage_only, discovery_diagnostic, can29_diagnostic, adapter_handoff")
	profile := flag.String("profile", "", "optional regular-workload protocol: can11 or can29")
	flag.Parse()
	if *output == "" {
		return fmt.Errorf("--output required")
	}
	root, e := filepath.Abs(*output)
	if e != nil {
		return e
	}
	valid := map[string]bool{"healthy": true, "reconnect": true, "malformed": true, "unsupported": true, "timeout": true, "no_data": true, "recovery": true, "handoff_retained": true, "handoff_unknown": true, "handoff_timeout": true, "physical_cadence": true, "fault_context_cadence": true, "oil_nonzero_rpm": true}
	if !valid[*scenario] {
		return fmt.Errorf("unknown scripted scenario")
	}
	optionValues := map[string]string{"origin": "scripted-fixture", "operating_state": "stationary_running", "workload": *workload, "reference_note": "Unmeasured scripted transcript; no physical reference comparison"}
	if *workload == obd.OilVerificationWorkload {
		optionValues["operating_state"] = "ignition_on_engine_off"
	}
	if *profile != "" {
		switch *profile {
		case "can11":
			optionValues["protocol_profile"] = "can11-single-frame-headers-pci"
		case "can29":
			optionValues["protocol_profile"] = "can29-normal-fixed-single-frame-headers-pci"
		default:
			return fmt.Errorf("unknown fixed profile")
		}
	}
	options, _ := json.Marshal(optionValues)
	const anchor int64 = 1700000000000
	const base int64 = 1000000000000
	l, e := mobile.NewLiveRecorder(root, string(options), anchor, base)
	if e != nil {
		return e
	}
	metadata := `{"protocol":"com.obdlink","name":"Scripted fixture","source":"synthetic"}`
	gen, e := l.Connected(metadata, base)
	if e == nil {
		e = l.NativeEvent(gen, base, "streams_ready", "scripted fixture")
	}
	if e != nil {
		return e
	}
	replies := map[string]string{"STPC\r": "OK\r>", "ATD\r": "ATD\rOK\r>", "ATE0\r": "ATE0\rOK\r>", "ATL0\r": "OK\r>", "ATM0\r": "OK\r>", "ATS1\r": "OK\r>", "ATH1\r": "OK\r>", "ATD0\r": "OK\r>", "ATCAF1\r": "OK\r>", "ATCFC1\r": "OK\r>", "ATR1\r": "OK\r>", "ATAT0\r": "OK\r>", "STP33\r": "OK\r>", "STPTO500\r": "OK\r>", "STPR\r": "33\r>", "STI\r": "STN2255 v5.8.1\r>", "0100\r": "7E8 06 41 00 08 10 00 00\r7E9 06 41 00 00 10 00 00\r>", "010C\r": "7E8 04 41 0C 0C 80\r7E9 04 41 0C 0F A0\r>", "0105\r": "7E8 03 41 05 7B\r>", "STVR\r": "13.45\r>"}
	replies["ATSH7DF\r"] = "OK\r>"
	replies["STCAF0\r"] = "OK\r>"
	replies["ATCRA\r"] = "OK\r>"
	replies["STFA\r"] = "OK\r>"
	replies["STPBRR\r"] = "500000\r>"
	replies["ATCS\r"] = "T:00 R:00\r>"
	if *workload == "adapter_handoff" {
		replies["STPR\r"] = "34\r>"
		replies["STPRS\r"] = "ISO 15765-4 CAN 29/500\r>"
		if *scenario == "handoff_unknown" {
			replies["STPR\r"] = "AUTO\r>"
			replies["STPRS\r"] = "AUTO\r>"
			replies["STPBRR\r"] = "?\r>"
		}
	}
	if *workload == "can29_diagnostic" || *profile == "can29" {
		replies["STP34\r"] = "OK\r>"
		replies["ATSH18DB33F1\r"] = "OK\r>"
		replies["STPR\r"] = "34\r>"
	}

	if *workload == obd.ExpandedWorkload || *workload == obd.DiscoveryWorkload {
		replies["0100\r"] = "7E8 06 41 00 0F 98 00 01\r>"
		replies["0120\r"] = "7E8 06 41 20 00 00 00 01\r>"
		replies["0140\r"] = "7E8 06 41 40 00 00 00 14\r>"
		replies["010D\r"] = "7E8 03 41 0D 32\r>"
		replies["0106\r"] = "7E8 04 41 06 90 FF\r>"
		replies["0107\r"] = "7E8 03 41 07 70\r>"
		replies["0108\r"] = "7E8 03 41 08 80\r>"
		replies["0109\r"] = "7E8 03 41 09 82\r>"
		replies["015C\r"] = "7E8 03 41 5C 8C\r>"
		replies["015E\r"] = "7E8 04 41 5E 00 F0\r>"
		if *scenario == "no_data" {
			replies["015E\r"] = "NO DATA\r>"
		}
	}
	if *workload == obd.DiagnosticRecordingWorkload || *workload == obd.FaultContextWorkload {
		replies["0100\r"] = "7E8 06 41 00 1F BA 80 01\r>"
		replies["0120\r"] = "7E8 06 41 20 20 00 00 00\r>"
		replies["0104\r"] = "7E8 03 41 04 FF\r>"
		replies["0106\r"] = "7E8 03 41 06 90\r>"
		replies["0107\r"] = "7E8 03 41 07 70\r>"
		replies["0108\r"] = "7E8 03 41 08 80\r>"
		replies["0109\r"] = "7E8 03 41 09 82\r>"
		replies["010B\r"] = "7E8 03 41 0B 40\r>"
		replies["010D\r"] = "7E8 03 41 0D 32\r>"
		replies["010F\r"] = "7E8 03 41 0F 45\r>"
		replies["0111\r"] = "7E8 03 41 11 33\r>"
		replies["0123\r"] = "7E8 04 41 23 04 00\r>"
	}
	if *workload == obd.OilVerificationWorkload {
		replies["010C\r"] = "18DAF110 04 41 0C 00 00\r18DAF117 04 41 0C 00 00\r>"
		if *scenario == "oil_nonzero_rpm" {
			replies["010C\r"] = "18DAF110 04 41 0C 00 00\r18DAF117 04 41 0C 0C 80\r>"
		}
		replies["ATSH18DA17F1\r"] = "OK\r>"
		replies["ATSH18DA10F1\r"] = "OK\r>"
		replies["0100\r"] = "7E8 06 41 00 08 12 00 01\r>"
		replies["0120\r"] = "7E8 06 41 20 00 00 00 01\r>"
		replies["0140\r"] = "7E8 06 41 40 00 00 00 10\r>"
		replies["010F\r"] = "7E8 03 41 0F 45\r>"
		replies["015C\r"] = "7E8 03 41 5C 55\r>"
	}
	if *workload == obd.FaultScanWorkload {
		replies["0101\r"] = "7E8 06 41 01 81 07 02 01\r>"
		replies["03\r"] = "7E8 04 43 01 01 33\r7E9 02 43 00\r>"
		replies["07\r"] = "7E8 10 08 47 03 01 33 03 00\r7E9 02 47 00\r7E8 21 43 00 00 00 00 00 00\r>"
		replies["0A\r"] = "NO DATA\r>"
		replies["020200\r"] = "7E8 05 42 02 00 01 33\r>"
		replies["020C00\r"] = "7E8 05 42 0C 00 0F A0\r>"
		replies["020500\r"] = "7E8 04 42 05 00 7B\r>"
	}
	supportAttempts := 0
	if *scenario == "unsupported" {
		replies["0100\r"] = "7E8 06 41 00 00 00 00 00\r>"
	}
	if *scenario == "malformed" {
		replies["010C\r"] = "7E8 04 41 0C 0C 80\r7E9 broken\r>"
	}
	lateAt := int64(-1)
	late := []byte(nil)
	timedOut := false
	offline := false
	var nextFixtureTick int64
	var oilResponder string
	duration := int64(210_000_000_000)
	if *scenario == "fault_context_cadence" {
		duration = 600_100_000_000
	}
	for now := int64(0); now <= duration; now += 100000000 {
		if now < nextFixtureTick {
			continue
		}
		if *scenario == "reconnect" && now == 100000000000 {
			if e = l.Disconnected(gen, base+now, "scripted physical loss"); e != nil {
				return e
			}
			offline = true
		}
		if offline && now == 103000000000 {
			gen, e = l.Connected(metadata, base+now)
			if e == nil {
				e = l.NativeEvent(gen, base+now, "streams_ready", "scripted fixture")
			}
			if e != nil {
				return e
			}
			offline = false
		}
		if now == 80000000000 && *workload != obd.OilVerificationWorkload && *workload != obd.DiscoveryWorkload && *workload != obd.FaultScanWorkload && *workload != "discovery_diagnostic" && *workload != "can29_diagnostic" && *workload != "adapter_handoff" {
			if _, e = l.Mark("Scripted manual evidence", base+now); e != nil {
				return e
			}
		}
		if lateAt >= 0 && now >= lateAt {
			if e = l.Receive(gen, base+now, late); e != nil {
				return e
			}
			lateAt = -1
		}
		command, err := l.NextCommand(base+now, anchor+now/1000000)
		if err != nil {
			return err
		}
		if len(command) == 0 {
			continue
		}
		response, ok := replies[string(command)]
		if *workload == obd.OilVerificationWorkload {
			switch string(command) {
			case "ATSH18DA17F1\r":
				oilResponder = "18DAF117"
			case "ATSH18DA10F1\r":
				oilResponder = "18DAF110"
			case "223A41\r":
				response, ok = oilResponder+" 05 62 3A 41 1C 10\r>", true
			case "223A48\r":
				response, ok = oilResponder+" 05 62 3A 48 08 E1\r>", true
			case "220202\r":
				response, ok = oilResponder+" 03 7F 22 31\r>", true
				if oilResponder == "18DAF110" {
					response = "NO DATA\r>"
				}
			}
		}
		if string(command) == "0100\r" {
			supportAttempts++
			if (*scenario == "no_data" && *workload != obd.ExpandedWorkload) || (*scenario == "recovery" && supportAttempts == 1) {
				response = "NO DATA\r>"
			}
		}
		if *workload == "can29_diagnostic" || *profile == "can29" {
			response = strings.NewReplacer("7E8", "18DAF110", "7E9", "18DAF118").Replace(response)
		}
		if !ok {
			return fmt.Errorf("unreviewed command %q", command)
		}
		if e = l.Accepted(gen, base+now+1000, command[:1]); e != nil {
			return e
		}
		if e = l.Accepted(gen, base+now+2000, command[1:]); e != nil {
			return e
		}
		if *scenario == "handoff_timeout" {
			continue
		}
		if *scenario == "timeout" && string(command) == "010C\r" && !timedOut {
			timedOut = true
			if *workload != obd.OilVerificationWorkload {
				lateAt = now + 2100000000
				late = []byte(response)
			}
			continue
		}
		replyDelay := int64(0)
		if *scenario == "physical_cadence" {
			replyDelay = 580_000_000
			if string(command) == "STVR\r" {
				replyDelay = 82_000_000
			}
			nextFixtureTick = now + replyDelay + 4000
		}
		if *scenario == "fault_context_cadence" {
			replyDelay = 604_000_000
			if string(command) == "STVR\r" {
				replyDelay = 113_000_000
			}
			nextFixtureTick = now + replyDelay + 4000
		}
		half := len(response) / 2
		if e = l.Receive(gen, base+now+replyDelay+3000, []byte(response[:half])); e != nil {
			return e
		}
		if e = l.Receive(gen, base+now+replyDelay+4000, []byte(response[half:])); e != nil {
			return e
		}
	}
	if e = l.Stop(base + duration + 1_000_000_000); e != nil {
		return e
	}
	fmt.Println(l.Path())
	return nil
}
