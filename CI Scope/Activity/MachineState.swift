// Reads what the agent on this Mac last wrote about itself: its mode and why, the temperature and the thermal level.
import Foundation

/// The agent's machine-state.json (agent/machine/statefile.go). Only `updatedAt` and `mode` must be there; keys the app
/// does not know are ignored, and values it does not know stay as text so they can never pass for a working Mac.
struct MachineState: Decodable, Equatable {
    /// Milliseconds since 1970; the agent writes the file at every temperature, every 2 s.
    var updatedAt: Double
    var mode: String
    var reason: String?
    var detail: String?
    var thermalLevel: String?
    /// The chip temperature in whole °C; `smoothedC` has the tenths.
    var hottestC: Int?
    var sensors: String?
    var keepAwake: Bool?
    var batteryMinPercent: Int?
    /// Missing in the file of an older agent, like the limits below.
    var smoothedC: Double?
    /// When the temperature was read, in milliseconds since 1970; missing also while it cannot be read.
    var sampledAt: Double?
    /// From here the agent takes no new check, and from `heatStopC` it slows down and stops the running ones.
    var heatHoldC: Double?
    var heatStopC: Double?

    var temperatureC: Double? { sensors == "unavailable" ? nil : smoothedC ?? hottestC.map(Double.init) }
    var measuredAt: Double { sampledAt ?? updatedAt }

    /// A state older than this was left behind by an agent that no longer runs.
    static let staleAfter: TimeInterval = 45

    /// The state in the file, or nil when the agent is not running: no file, not a state, or not written lately. A time
    /// that far in the future is as wrong as one in the past.
    static func load(from url: URL, now: Date = Date()) -> MachineState? {
        guard let data = try? Data(contentsOf: url), let state = try? JSONDecoder().decode(MachineState.self, from: data),
            abs(now.timeIntervalSince1970 - state.measuredAt / 1000) <= staleAfter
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
