package obd

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
)

// These two source addresses appeared in both parked oil captures and returned
// bank-specific fuel trims in the earlier diagnostic recording. The mapping to
// ECM1/ECM2 is provisional. Try the bank-2 candidate first.
type OilProbe struct {
	Key, Command, Target, Responder, DID string
}

var oilProbes = []OilProbe{
	{"oil_header_17", "ATSH18DA17F1\r", "18DA17F1", "", ""},
	{"oil_17_3a41", "223A41\r", "18DA17F1", "18DAF117", "3A41"},
	{"oil_17_3a48", "223A48\r", "18DA17F1", "18DAF117", "3A48"},
	{"oil_17_0202", "220202\r", "18DA17F1", "18DAF117", "0202"},
	{"oil_header_10", "ATSH18DA10F1\r", "18DA10F1", "", ""},
	{"oil_10_3a41", "223A41\r", "18DA10F1", "18DAF110", "3A41"},
	{"oil_10_3a48", "223A48\r", "18DA10F1", "18DAF110", "3A48"},
	{"oil_10_0202", "220202\r", "18DA10F1", "18DAF110", "0202"},
	{"oil_header_restore", "ATSH18DB33F1\r", "18DB33F1", "", ""},
}

func OilProbes() []OilProbe { return append([]OilProbe(nil), oilProbes...) }

type OilReply struct {
	ResponseCAN string   `json:"response_can,omitempty"`
	PayloadHex  string   `json:"payload_hex,omitempty"`
	PayloadSize int      `json:"payload_length"`
	Status      string   `json:"status"`
	NRC         string   `json:"negative_response_code,omitempty"`
	Value       *float64 `json:"candidate_value"`
	Unit        string   `json:"unit,omitempty"`
}

func (p OilProbe) Parse(frame []byte) (OilReply, error) {
	result := OilReply{Status: "protocol_error"}
	if len(frame) == 0 || frame[len(frame)-1] != '>' || strings.Count(string(frame), ">") != 1 {
		return result, fmt.Errorf("missing oil probe reply boundary")
	}
	body := string(frame[:len(frame)-1])
	if p.DID == "" {
		if strings.TrimSpace(body) == "OK" {
			result.Status = "ok"
			return result, nil
		}
		return result, fmt.Errorf("oil probe header was not acknowledged")
	}
	if compact(body) == "NODATA" {
		result.Status = "no_data"
		return result, nil
	}
	var payload faultPayload
	for _, line := range strings.FieldsFunc(body, func(r rune) bool { return r == '\r' || r == '\n' }) {
		line = compact(line)
		if line == "" || line == compact(p.Command) {
			continue
		}
		ecu, data, err := faultCANFrame(CAN29Profile, line)
		if err != nil || ecu != p.Responder || (payload.size > 0 && len(payload.data) == payload.size) {
			return result, fmt.Errorf("foreign, repeated or malformed oil probe frame")
		}
		result.ResponseCAN = ecu
		if err := payload.appendFrame(data); err != nil {
			return result, err
		}
	}
	result.PayloadSize = len(payload.data)
	result.PayloadHex = hex.EncodeToString(payload.data)
	if len(payload.data) != payload.size || len(payload.data) < 3 {
		return result, fmt.Errorf("incomplete oil probe payload")
	}
	if len(payload.data) == 3 && payload.data[0] == 0x7f && payload.data[1] == 0x22 {
		result.NRC = hex.EncodeToString(payload.data[2:])
		result.Status = "negative_response"
		return result, nil
	}
	if payload.data[0] != 0x62 || !strings.EqualFold(hex.EncodeToString(payload.data[1:3]), p.DID) {
		return result, fmt.Errorf("unexpected oil response service or identifier")
	}
	result.Status = "positive_unverified_length"
	data := payload.data[3:]
	if p.DID == "0202" {
		// Published bridge layout, unverified for this 2.9L ECU.
		if len(data) != 4 {
			return result, nil
		}
		data = data[2:]
	}
	if len(data) != 2 {
		return result, nil
	}
	raw := binary.BigEndian.Uint16(data)
	if raw == 0xffff {
		result.Status = "positive_possible_sentinel"
		return result, nil
	}
	value := float64(raw)
	switch p.DID {
	case "3A41":
		result.Unit = "mL"
	case "3A48":
		value /= 32
		result.Unit = "mm"
	case "0202":
		value = value/10 - 40
		result.Unit = "degC"
	}
	result.Status, result.Value = "positive_candidate", &value
	return result, nil
}
