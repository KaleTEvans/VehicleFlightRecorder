import Foundation

enum StationaryProtocol: String, CaseIterable {
    case can11 = "can11-single-frame-headers-pci"
    case can29 = "can29-normal-fixed-single-frame-headers-pci"
    var title: String { self == .can29 ? "CAN 29-bit / 500 kbps" : "CAN 11-bit / 500 kbps" }
    static func title(_ raw: String?) -> String {
        if raw == "adapter-state-only" { return "Adapter settings only" }
        guard let raw, let value = Self(rawValue: raw) else { return "Unknown / not recorded" }
        return value.title
    }
}

struct SessionInfo: Codable, Identifiable {
    let sessionId: String
    let source: String?
    let profileId: String?
    let live: LiveSessionInfo?
    let startTimeUnixMs: Int64
    let endTimeUnixMs: Int64?
    let state: String
    let observationCount: Int64
    let eventCount: Int64
    let incidentCount: Int64
    var id: String { sessionId }
    var started: Date { Date(timeIntervalSince1970: Double(startTimeUnixMs) / 1000) }
    var duration: String {
        guard let end = endTimeUnixMs else { return "In progress / incomplete" }
        return String(format: "%02d:%02d", (end - startTimeUnixMs) / 60000, ((end - startTimeUnixMs) / 1000) % 60)
    }
}
struct LiveSessionInfo: Codable {
    let startOrigin: String?
    let policyVersion: String?
    let resumedFromSessionId: String?
    let origin: String
    let operatingState: String
    let workload: String
    let protocolProfile: String?
    var protocolTitle: String { StationaryProtocol.title(protocolProfile) }
    var workloadTitle: String {
        switch workload {
        case "oil_level_verification": return "Experimental oil level verification"
        case "rpm_only": return "RPM only"
        case "standard_pid_discovery": return "Standard PID discovery"
        case "standard_fault_scan": return "Standard fault scan"
        case "standard_fault_context": return "Fault-context recording"
        case "standard_diagnostic_recording": return "Standard diagnostic recording"
        case "standard_expanded": return "Expanded standard OBD"
        case "coolant_only": return "Coolant only"
        case "voltage_only": return "Adapter voltage only"
        case "combined": return "Combined"
        case "discovery_diagnostic": return "Discovery diagnostic"
        case "can29_diagnostic": return "CAN 29-bit diagnostic"
        case "adapter_handoff": return "Adapter handoff capture"
        default: return "Unknown (\(workload))"
        }
    }
    var requestedReadings: String {
        switch workload {
        case "oil_level_verification": return "Advertised oil temperature, RPM, coolant and intake temperature, plus adapter voltage"
        case "rpm_only": return "Engine RPM"
        case "standard_pid_discovery": return "One read per advertised standard PID"
        case "standard_fault_scan": return "Emissions fault codes, monitor status and freeze-frame data"
        case "standard_fault_context": return "RPM, speed, engine load, throttle and fuel rail pressure, with coolant and adapter voltage"
        case "standard_diagnostic_recording": return "RPM, speed, coolant, load, intake pressure and temperature, throttle, fuel pressure and trims, adapter voltage"
        case "standard_expanded": return "Baseline readings, vehicle speed, fuel trims, oil temperature and fuel rate when supported"
        case "coolant_only": return "Coolant temperature"
        case "voltage_only": return "Adapter input voltage"
        case "combined": return "Engine RPM, coolant temperature, adapter input voltage"
        case "discovery_diagnostic", "can29_diagnostic": return "Adapter voltage; RPM/coolant after valid ECU discovery"
        case "adapter_handoff": return "Adapter protocol settings only; no vehicle readings"
        default: return "Unknown"
        }
    }
    var operatingStateTitle: String {
        switch operatingState {
        case "shutdown_settling": return "Shutdown / settling"
        case "stationary_running": return "Engine running / stationary"
        case "ignition_on_engine_off": return "Ignition on / engine off"
        default: return "Unknown (\(operatingState))"
        }
    }
    var originTitle: String {
        switch origin {
        case "physical": return "Physical adapter"
        case "native-fixture": return "Simulated native test fixture"
        default: return "Unknown (\(origin))"
        }
    }
}
struct Reading: Codable, Identifiable {
    let signalId: String
    let value: Double
    let unit: String
    let quality: String
    let timestampUnixMs: Int64
    var id: String { signalId }
    var display: String { quality == "valid" ? String(format: "%.1f %@", value, unit) : quality.capitalized }
}
struct EvidenceReference: Codable {
    let file: String
    let line: Int64
    let recordSequence: Int64
    let timestampUnixMs: Int64
}
struct TriggerInfo: Codable, Identifiable {
    let triggerId: String
    let triggerType: String
    let timestampUnixMs: Int64
    let severity: String
    let category: String
    let label: String?
    let evidence: EvidenceReference
    var id: String { triggerId }
}
struct CoverageGap: Codable, Identifiable {
    let startTimeUnixMs: Int64
    let endTimeUnixMs: Int64
    let reason: String
    var id: String { "\(startTimeUnixMs)-\(endTimeUnixMs)" }
}
struct IncidentInfo: Codable, Identifiable {
    let incidentId: String
    let sessionId: String
    let triggerTimeUnixMs: Int64
    let triggerType: String
    let severity: String
    let status: String
    let manual: Bool
    let preWindowSeconds: Double
    let postWindowSeconds: Double
    let availableStartUnixMs: Int64
    let availableEndUnixMs: Int64
    let windowEndUnixMs: Int64
    let triggers: [TriggerInfo]
    let coverageGaps: [CoverageGap]
    let incompleteReasons: [String]
    let relatedIncidentIds: [String]
    var id: String { incidentId }
    var title: String { triggerType.replacingOccurrences(of: "_", with: " ").capitalized }
    var capturedSeconds: Double { Double(availableEndUnixMs - availableStartUnixMs) / 1000 }
}
struct StoredSession: Codable, Identifiable {
    let session: SessionInfo
    let incidents: [IncidentInfo]
    let sizeBytes: Int64
    var id: String { session.id }
}
struct CoreSnapshot: Codable {
    let bridgeVersion: Int64
    let coreVersion: String
    let packVersion: String
    let state: String
    let elapsedMs: Int64
    let durationMs: Int64
    let logicalTimeUnixMs: Int64
    let session: SessionInfo?
    let signals: [Reading]
    let modules: [String: String]
    let incidents: [IncidentInfo]
    let mockTransportState: String
    let physicalAdapterState: String
    let error: String
    var active: Bool { state == "recording" }
    var elapsed: String { String(format: "%02d:%02d", elapsedMs / 60000, (elapsedMs / 1000) % 60) }
}
struct EvidenceRecord: Codable {
    let signalId: String?
    let eventType: String?
    let value: Double?
    let unit: String?
    let quality: String?
}
struct EvidenceEntry: Codable, Identifiable {
    let reference: EvidenceReference
    let record: EvidenceRecord
    var id: String { "\(reference.file):\(reference.line)" }
    var title: String { record.eventType ?? record.signalId ?? "Evidence" }
    var detail: String {
        if let value = record.value { return "\(value) \(record.unit ?? "") · \(record.quality ?? "unknown")" }
        return "Event · sequence \(reference.recordSequence)"
    }
}
struct IncidentPage: Codable {
    let incident: IncidentInfo
    let timeline: [EvidenceEntry]
    let triggerOffsets: [String: Int64]
    let totalRecords: Int64
    let nextOffset: Int64
    let hasMore: Bool
}
struct SessionPage: Codable {
    let sessions: [StoredSession]
    let totalSessions: Int64
    let nextOffset: Int64
    let hasMore: Bool
}
func decodeCore<T: Decodable>(_ type: T.Type, _ json: String) throws -> T {
    guard json.utf8.count <= 8 * 1024 * 1024 else {
        throw BridgeFailure(category: "resource_limit", operation: "decode", detail: "Bridge response exceeds 8 MiB")
    }
    do {
        let decoder = JSONDecoder()
        decoder.keyDecodingStrategy = .convertFromSnakeCase
        let value = try decoder.decode(type, from: Data(json.utf8))
        if let snapshot = value as? CoreSnapshot, snapshot.bridgeVersion != RecorderService.supportedBridgeVersion {
            throw BridgeFailure(category: "unsupported_version", operation: "decode", detail: "Unsupported snapshot bridge version")
        }
        return value
    } catch { throw BridgeFailure.translated(error, operation: "decode") }
}
