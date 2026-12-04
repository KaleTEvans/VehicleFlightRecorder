package obd

import "testing"

func TestOilProbeCandidateReply(t *testing.T) {
	tests := []struct {
		step                int
		frame, status, unit string
		value               float64
	}{
		{1, "18DAF117 05 62 3A 41 1C 10\r>", "positive_candidate", "mL", 7184},
		{2, "18DAF117 05 62 3A 48 08 E1\r>", "positive_candidate", "mm", 71.03125},
		{3, "18DAF117 07 62 02 02 00 00 02 12\r>", "positive_candidate", "degC", 13},
		{1, "18DAF117 05 62 3A 41 FF FF\r>", "positive_possible_sentinel", "", 0},
		{1, "18DAF117 04 62 3A 41 FF\r>", "positive_unverified_length", "", 0},
		{1, "18DAF117 03 7F 22 31\r>", "negative_response", "", 0},
		{1, "NO DATA\r>", "no_data", "", 0},
		{1, "18DAF110 05 62 3A 41 1C 10\r>", "protocol_error", "", 0},
		{1, "18DAF117 05 62 3A 48 1C 10\r>", "protocol_error", "", 0},
	}
	for _, tc := range tests {
		t.Run(tc.frame, func(t *testing.T) {
			got, err := OilProbes()[tc.step].Parse([]byte(tc.frame))
			if got.Status != tc.status || (err != nil) != (tc.status == "protocol_error") {
				t.Fatalf("result %+v, error %v", got, err)
			}
			if tc.unit == "" {
				if got.Value != nil {
					t.Fatalf("unexpected candidate %v", *got.Value)
				}
			} else if got.Value == nil || *got.Value != tc.value || got.Unit != tc.unit {
				t.Fatalf("wrong candidate %+v", got)
			}
		})
	}
}
