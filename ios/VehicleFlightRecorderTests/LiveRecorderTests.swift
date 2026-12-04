import XCTest
import VehicleFlightRecorderCore
@testable import VehicleFlightRecorder

final class LiveRecorderTests: XCTestCase {
    func testNativeLiveBridgeHistoryEvidenceAndZIP() async throws {
        let documents = try FileManager.default.url(for: .documentDirectory, in: .userDomainMask, appropriateFor: nil, create: true)
        let root = documents.appendingPathComponent("NativeAcceptance/Live/\(UUID().uuidString)/Sessions", isDirectory: true)
        let base: Int64 = 1_000_000_000_000, anchor: Int64 = 1_700_000_000_000
        let session = try GoLiveSession(root: root, operatingState: "stationary_running", workload: "combined", reference: "Native scripted transcript, not physical measurements", origin: "native-fixture", wallMS: anchor, nativeNS: base)
        let core = session.core
        let initial = try decodeCore(LiveSnapshot.self, core.snapshot())
        XCTAssertEqual(initial.state, "waiting_for_adapter")
        XCTAssertTrue(initial.capabilities.isEmpty)
        XCTAssertTrue(initial.readings.isEmpty)
        var generation: Int64 = 0
        try core.connected("{\"protocol\":\"com.obdlink\",\"name\":\"Native scripted fixture\"}", nativeNS: base, generation: &generation)
        // No request before native stream readiness.
        XCTAssertTrue(try GoLiveSession.command(core, nativeNS: base, wallMS: anchor).isEmpty)
        try core.nativeEvent(generation, nativeNS: base, kind: "streams_ready", detail: "Native fixture")
        let replies = ["STPC\r": "OK\r>", "ATD\r": "ATD\rOK\r>", "ATE0\r": "ATE0\rOK\r>", "ATL0\r": "OK\r>", "ATM0\r": "OK\r>", "ATS1\r": "OK\r>", "ATH1\r": "OK\r>", "ATD0\r": "OK\r>", "ATCAF1\r": "OK\r>", "ATCFC1\r": "OK\r>", "ATR1\r": "OK\r>", "ATAT0\r": "OK\r>", "STP33\r": "OK\r>", "STPTO500\r": "OK\r>", "STPR\r": "33\r>", "STI\r": "STN2255 v5.8.1\r>", "0100\r": "7E8 06 41 00 08 10 00 00\r7E9 06 41 00 00 10 00 00\r>", "010C\r": "7E8 04 41 0C 0C 80\r7E9 04 41 0C 0F A0\r>", "0105\r": "7E8 03 41 05 7B\r>", "STVR\r": "13.45\r>"]
        var incidentID = ""
        for step in 0...2100 {
            let now = Int64(step) * 100_000_000
            if step == 800 {
                var error: NSError?
                incidentID = core.mark("Native manual evidence", nativeNS: base + now, error: &error)
                if let error { throw error }
            }
            let command: Data = try GoLiveSession.command(core, nativeNS: base + now, wallMS: anchor + now / 1_000_000)
            guard !command.isEmpty else { continue }
            let request = String(decoding: command, as: UTF8.self)
            let response = Data(try XCTUnwrap(replies[request], "Unreviewed request: \(request)").utf8)
            try core.accepted(generation, nativeNS: base + now + 1000, data: Data(command.prefix(1)))
            try core.accepted(generation, nativeNS: base + now + 2000, data: Data(command.dropFirst()))
            let half = response.count / 2
            try core.receive(generation, nativeNS: base + now + 3000, data: Data(response.prefix(half)))
            try core.receive(generation, nativeNS: base + now + 4000, data: Data(response.dropFirst(half)))
        }
        try core.stop(base + 211_000_000_000)
        let snapshot = try decodeCore(LiveSnapshot.self, core.snapshot())
        XCTAssertEqual(snapshot.state, "complete")
        XCTAssertEqual(snapshot.readings.count, 4)
        XCTAssertEqual(snapshot.incidents.count, 1)
        XCTAssertEqual(snapshot.incidents[0].status, "captured")
        let history = try RecorderService(history: root)
        let rows = try await history.sessions()
        XCTAssertEqual(rows.count, 1)
        XCTAssertEqual(rows[0].session.source, "obd-live")
        let page = try await history.incident(session: rows[0].id, id: incidentID, offset: 0)
        XCTAssertEqual(page.incident.status, "captured")
        XCTAssertFalse(page.timeline.isEmpty)
        let archive = try await history.archive(rows[0].id)
        let output = documents.appendingPathComponent("NativeAcceptance/Exports", isDirectory: true)
        try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
        try FileManager.default.copyItem(at: archive, to: output.appendingPathComponent(archive.lastPathComponent))
        try await history.close()
    }
    func testNativeDiagnosticNoDataAndRecoveryExports() async throws {
        for recovery in [false, true] {
            let result = try DiscoveryDiagnosticFixture.make(recovery: recovery)
            let snapshot = result.snapshot
            XCTAssertTrue(snapshot.isDiagnostic)
            XCTAssertTrue(snapshot.initialized)
            let discovery = try XCTUnwrap(snapshot.discovery)
            XCTAssertEqual(discovery.setupComplete, 21)
            XCTAssertEqual(discovery.setupTotal, 21)
            XCTAssertGreaterThanOrEqual(discovery.attempts, 3)
            XCTAssertEqual(discovery.outcome, recovery ? "ok" : "no_data")
            XCTAssertEqual(discovery.canStatus, "T:00 R:00")
            XCTAssertEqual(snapshot.readings.contains { $0.signalId == "powertrain.engine.rpm" }, recovery)
            XCTAssertEqual(snapshot.readings.contains { $0.signalId == "powertrain.coolant.temperature" }, recovery)
            XCTAssertTrue(snapshot.readings.contains { $0.signalId == "electrical.adapter_voltage" })
            let service = try RecorderService(history: result.root)
            let archive = try await service.archive(result.sessionID)
            let docs = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
            let output = docs.appendingPathComponent("NativeAcceptance/Exports", isDirectory: true)
            try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
            try FileManager.default.copyItem(at: archive, to: output.appendingPathComponent(archive.lastPathComponent))
            try await service.close()
        }
    }

    func testNativeAdapterOnlyHandoffExports() async throws {
        for kind in ["retained", "unknown", "timeout"] {
            let result = try AdapterHandoffFixture.make(kind: kind)
            XCTAssertEqual(result.snapshot.state, "complete")
            XCTAssertFalse(result.snapshot.active)
            XCTAssertTrue(result.snapshot.isHandoff)
            XCTAssertTrue(result.snapshot.readings.isEmpty)
            XCTAssertTrue(result.snapshot.capabilities.isEmpty)
            let state = try XCTUnwrap(result.snapshot.adapterState)
            XCTAssertEqual(state.captured, kind == "timeout" ? 0 : 3)
            if kind == "retained" { XCTAssertEqual(state.protocolNumber, "34") }
            if kind == "unknown" { XCTAssertEqual(state.protocolNumber, "AUTO"); XCTAssertEqual(state.baud, "?") }
            let service = try RecorderService(history: result.root)
            let rows = try await service.sessions()
            XCTAssertEqual(rows.first?.session.profileId, "adapter-state-only")
            let archive = try await service.archive(result.sessionID)
            let docs = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
            let output = docs.appendingPathComponent("NativeAcceptance/Exports", isDirectory: true)
            try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
            try FileManager.default.copyItem(at: archive, to: output.appendingPathComponent(archive.lastPathComponent))
            try await service.close()
        }
    }

    func testNativeCAN29NoDataRecoveryAndTimeoutExports() async throws {
        for kind in ["no_data", "recovery", "timeout"] {
            let result = try DiscoveryDiagnosticFixture.make(recovery: kind != "no_data", can29: true, timeoutRPM: kind == "timeout")
            let snapshot = result.snapshot
            XCTAssertTrue(snapshot.isDiagnostic)
            XCTAssertTrue(snapshot.initialized)
            XCTAssertEqual(snapshot.workload, "can29_diagnostic")
            XCTAssertEqual(snapshot.discovery?.setupComplete, 21)
            XCTAssertEqual(snapshot.discovery?.outcome, kind == "no_data" ? "no_data" : "ok")
            let ecuRows = snapshot.readings.filter { $0.ecu != "adapter" }
            if kind == "no_data" { XCTAssertTrue(ecuRows.isEmpty) }
            else {
                XCTAssertEqual(Set(ecuRows.map { $0.ecu }), Set(["18DAF110", "18DAF118"]))
                XCTAssertTrue(ecuRows.contains { $0.signalId == "powertrain.coolant.temperature" && $0.value == 83 })
                XCTAssertTrue(ecuRows.contains { $0.signalId == "powertrain.engine.rpm" && $0.value == 800 })
                XCTAssertTrue(ecuRows.contains { $0.signalId == "powertrain.engine.rpm" && $0.value == 1000 })
            }
            let service = try RecorderService(history: result.root)
            let rows = try await service.sessions()
            XCTAssertEqual(rows.first?.session.profileId, "generic-obd-can29-500")
            let archive = try await service.archive(result.sessionID)
            let docs = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
            let output = docs.appendingPathComponent("NativeAcceptance/Exports", isDirectory: true)
            try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
            try FileManager.default.copyItem(at: archive, to: output.appendingPathComponent(archive.lastPathComponent))
            try await service.close()
        }
    }

    func testNativePIDDiscoveryAutoSavesExportableRawEvidence() async throws {
        let result = try RegularCAN29Fixture.make(kind: "standard_pid_discovery")
        XCTAssertEqual(result.snapshot.state, "complete")
        XCTAssertEqual(result.snapshot.endReason, "pid_discovery_completed")
        XCTAssertTrue(result.snapshot.readings.isEmpty)
        let service = try RecorderService(history: result.root)
        let archive = try await service.archive(result.sessionID)
        XCTAssertTrue(FileManager.default.fileExists(atPath: archive.path))
        try await service.close()
    }

    func testFaultScanPresentationGroupsCodesAndFlagsAllOnes() throws {
        let repeated = LiveFaultScan.Responder(ecu: "18DAF110", outcome: "reply",
            codes: ["U0101", "U0101", "U0002", "U0001", "U0002"], mil: nil, codeCount: nil, dataBase64: nil)
        XCTAssertEqual(repeated.description(for: "confirmed_codes"), "U0101 ×2, U0002 ×2, U0001")
        XCTAssertEqual(repeated.codes?.count, 5)
        let rpm = LiveFaultScan.Responder(ecu: "18DAF118", outcome: "reply",
            codes: nil, mil: nil, codeCount: nil, dataBase64: Data([0xff, 0xff]))
        XCTAssertEqual(rpm.description(for: "freeze_frame_rpm"), "Suspect RPM · raw FF FF")
        let coolant = LiveFaultScan.Responder(ecu: "18DAF118", outcome: "reply",
            codes: nil, mil: nil, codeCount: nil, dataBase64: Data([0xff]))
        XCTAssertEqual(coolant.description(for: "freeze_frame_coolant"), "Suspect coolant temperature · raw FF")
    }

    func testNativeStandardFaultScanSavesCodesAndExport() async throws {
        let result = try RegularCAN29Fixture.make(kind: "standard_fault_scan")
        XCTAssertEqual(result.snapshot.endReason, "fault_scan_completed")
        let scan = try XCTUnwrap(result.snapshot.faultScan)
        XCTAssertEqual(scan.queries.count, 7)
        XCTAssertEqual(scan.queries.first(where: { $0.key == "permanent_codes" })?.outcome, "no_data")
        XCTAssertTrue(scan.results?.contains(where: { $0.responders.contains(where: { $0.codes?.contains("P0133") == true }) }) == true)
        let service = try RecorderService(history: result.root)
        let archive = try await service.archive(result.sessionID)
        XCTAssertTrue(FileManager.default.fileExists(atPath: archive.path))
        try await service.close()
    }

    func testNativeOilVerificationExportsCSVAndJSONL() async throws {
        let fixture = try RegularCAN29Fixture.make(kind: "oil_level_verification")
        XCTAssertEqual(fixture.snapshot.state, "complete")
        XCTAssertEqual(fixture.snapshot.endReason, "stationary_test_duration_limit")
        XCTAssertEqual(fixture.snapshot.session?.live?.operatingStateTitle, "Ignition on / engine off")
        let oil = fixture.snapshot.readings.first { $0.signalId == "powertrain.oil.temperature" }
        XCTAssertEqual(oil?.value, 45)
        XCTAssertEqual(oil?.ecu, "18DAF110")
        XCTAssertFalse(fixture.snapshot.oilResponseHex?.isEmpty ?? true)

        let service = try RecorderService(history: fixture.root)
        let archive = try await service.archive(fixture.sessionID)
        let bytes = try Data(contentsOf: archive)
        for content in ["observations.csv", "observations.jsonl", "raw/transport.jsonl",
                        "oil_probe_results", "18DA17F1", "positive_candidate", "negative_response",
                        "timestamp_unix_ms,session_id,signal_id,module,value,unit",
                        "\"powertrain.oil.temperature\",\"18DAF110\",\"45\",\"degC\""] {
            XCTAssertNotNil(bytes.range(of: Data(content.utf8)), "Missing ZIP content: \(content)")
        }
        let documents = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
        let output = documents.appendingPathComponent("NativeAcceptance/Exports", isDirectory: true)
        try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
        try FileManager.default.copyItem(at: archive, to: output.appendingPathComponent(archive.lastPathComponent))
        try await service.close()
    }

    func testNativeFaultContextRecordsAndExportsSelectedSignals() async throws {
        let result = try RegularCAN29Fixture.make(kind: "standard_fault_context")
        XCTAssertEqual(result.snapshot.state, "complete")
        XCTAssertEqual(Set(result.snapshot.readings.map { $0.signalId }), [
            "powertrain.engine.rpm", "powertrain.vehicle.speed",
            "powertrain.engine.calculated_load", "powertrain.throttle.position",
            "powertrain.fuel.rail_pressure_gauge", "powertrain.coolant.temperature",
            "electrical.adapter_voltage"
        ])
        let service = try RecorderService(history: result.root)
        let archive = try await service.archive(result.sessionID)
        XCTAssertTrue(FileManager.default.fileExists(atPath: archive.path))
        try await service.close()
    }

    func testNativeRegularCAN29WorkloadsIncidentsAndRecoveryExports() async throws {
        for kind in ["reconnect", "partial", "rpm_only", "coolant_only", "voltage_only", "no_data"] {
            let result = try RegularCAN29Fixture.make(kind: kind)
            let snapshot = result.snapshot
            XCTAssertEqual(snapshot.state, "complete")
            XCTAssertEqual(snapshot.protocolProfile, StationaryProtocol.can29.rawValue)
            XCTAssertFalse(snapshot.isDiagnostic)
            XCTAssertEqual(snapshot.discovery?.setupComplete, 21)
            if kind == "reconnect" {
                XCTAssertTrue(result.clearedOnReconnect)
                XCTAssertEqual(snapshot.generation, 2)
                XCTAssertEqual(snapshot.incidents.first?.status, "captured")
                XCTAssertEqual(snapshot.readings.count, 7)
                XCTAssertEqual(Set(snapshot.readings.filter { $0.ecu != "adapter" }.map { $0.ecu }), Set(["18DAF110", "18DAF117", "18DAF118"]))
            } else if kind == "partial" { XCTAssertEqual(snapshot.incidents.first?.status, "partial") }
            else { XCTAssertTrue(snapshot.incidents.isEmpty) }
            let expected: Set<String>
            switch kind {
            case "rpm_only": expected = ["powertrain.engine.rpm"]
            case "coolant_only": expected = ["powertrain.coolant.temperature"]
            case "voltage_only", "no_data": expected = ["electrical.adapter_voltage"]
            default: expected = ["powertrain.engine.rpm", "powertrain.coolant.temperature", "electrical.adapter_voltage"]
            }
            XCTAssertEqual(Set(snapshot.readings.map { $0.signalId }), expected)
            let service = try RecorderService(history: result.root)
            let rows = try await service.sessions()
            XCTAssertEqual(rows.first?.session.live?.protocolTitle, "CAN 29-bit / 500 kbps")
            if let incident = snapshot.incidents.first {
                let detail = try await service.incident(session: result.sessionID, id: incident.incidentId, offset: 0)
                XCTAssertFalse(detail.timeline.isEmpty)
                XCTAssertEqual(detail.incident.status, kind == "partial" ? "partial" : "captured")
            }
            let archive = try await service.archive(result.sessionID)
            let docs = FileManager.default.urls(for: .documentDirectory, in: .userDomainMask)[0]
            let output = docs.appendingPathComponent("NativeAcceptance/Exports", isDirectory: true)
            try FileManager.default.createDirectory(at: output, withIntermediateDirectories: true)
            try FileManager.default.copyItem(at: archive, to: output.appendingPathComponent(archive.lastPathComponent))
            try await service.close()
        }
    }

}
