// Reads what the agent on this Mac last wrote about itself: its mode and why, the temperature and the thermal level.
import Foundation

/// The agent's machine-state.json (agent/machine/statefile.go). Only `updatedAt` and `mode` must be there; keys the app
/// does not know are ignored, and values it does not know stay as text so they can never pass for a working Mac.
struct MachineState: Decodable, Equatable {
    /// Milliseconds since 1970; the agent writes the file at least every 10 s.
    var updatedAt: Double
    var mode: String
    var reason: String?
    var detail: String?
    var thermalLevel: String?
    /// The hottest chip sensor in °C.
    var hottestC: Int?
    var sensors: String?
    var keepAwake: Bool?
    var batteryMinPercent: Int?

    /// A file older than this was left behind by an agent that no longer runs.
    static let staleAfter: TimeInterval = 45

    /// The state in the file, or nil when the agent is not running: no file, not a state, or not written lately. A time
    /// that far in the future is as wrong as one in the past.
    static func load(from url: URL, now: Date = Date()) -> MachineState? {
        guard let data = try? Data(contentsOf: url), let state = try? JSONDecoder().decode(MachineState.self, from: data),
            abs(now.timeIntervalSince1970 - state.updatedAt / 1000) <= staleAfter
        else { return nil }
        return state
    }

    /// The agent's file. A Debug build takes another one from the launch argument `-CIScopeMachineStatePath <file>`.
    static var fileURL: URL {
        #if DEBUG
            let arguments = UserDefaults.standard.volatileDomain(forName: UserDefaults.argumentDomain)
            if let path = arguments["CIScopeMachineStatePath"] as? String { return URL(fileURLWithPath: path) }
        #endif
        return V2AgentLaunchManager().stateRootURL.appendingPathComponent("machine-state.json")
    }
}
