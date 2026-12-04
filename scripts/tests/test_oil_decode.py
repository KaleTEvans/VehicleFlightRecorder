import unittest

from scripts.oil_decode import inspect_response


class OilLeadTests(unittest.TestCase):
    def inspect(self, request, response):
        return inspect_response(bytes.fromhex(request), bytes.fromhex(response))

    def test_stage1_offsets_and_scale(self):
        for did, data, value in [
            ("0202", "DE AD 01 F4", 10),
            ("0205", "DE AD AB 14", 2),
            ("0206", "DE AD 02 EE", 75),
            ("0213", "DE AD 02 EC", 7.48),
        ]:
            with self.subTest(did=did):
                row = self.inspect("22 " + did, "62 " + did + " " + data)
                self.assertEqual(row["candidate"], value)
                self.assertEqual(row["status"], "unverified_formula")
                self.assertEqual(row["measurement_validity"], "unknown")

    def test_absent_negative_wrong_identifier_and_sentinel_never_become_zero(self):
        for data, status in [
            ("", "no_response"),
            ("7F 22 31", "negative_response"),
            ("62 02 02 00 00 00 00", "unexpected_payload"),
            ("62 02 06 00 00 01", "unexpected_payload"),
            ("62 02 06 00 00 FF FF", "possible_sentinel"),
        ]:
            with self.subTest(data=data):
                row = self.inspect("22 02 06", data)
                self.assertEqual(row["status"], status)
                self.assertIsNone(row["candidate"])

    def test_repeated_identical_payload_has_no_inferred_measurement_time(self):
        a = self.inspect("22 02 06", "62 02 06 00 00 02 EE")
        b = self.inspect("22 02 06", "62 02 06 00 00 02 EE")
        self.assertEqual(a, b)
        self.assertIsNone(b["measurement_time"])
