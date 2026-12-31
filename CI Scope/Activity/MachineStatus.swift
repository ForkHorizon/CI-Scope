// Turns the agent's machine state into the words and signal colors of the "This Mac" tile.
import SwiftUI

/// What a line on the tile means; the theme keeps amber for "needs a look" and red for alarms.
enum MachineTone: Equatable {
    case good, plain, quiet, warning, alarm

    var color: Color {
        switch self {
        case .good: NothingTheme.green
        case .plain: NothingTheme.ink
        case .quiet: NothingTheme.inkDim
        case .warning: NothingTheme.amber
        case .alarm: NothingTheme.red
        }
    }
}

/// The tile's content; `state` is nil when the agent is not running.
struct MachineStatus: Equatable {
    var headline: String
    var tone: MachineTone
    var detail: String
    var temperature: String?
    var temperatureTone = MachineTone.plain
    /// Nil when the agent is not running: an old level would look like the current one.
    var thermalLevel: String?
    var thermalTone = MachineTone.quiet
    var keepsAwake = false

    init(_ state: MachineState?) {
        guard let state else {
            (headline, tone, detail) = ("Agent not running", .quiet, "No recent state from the agent on this Mac")
            return
        }
        (headline, tone) = Self.mode(state)
        detail = state.detail ?? ""
        if state.sensors != "unavailable", let celsius = state.hottestC { temperature = "\(celsius) °C" }
        if Self.isHot(state) {
            temperatureTone = tone
            if let temperature { headline += " · \(temperature)" }
        }
        let level = state.thermalLevel ?? ""
        thermalLevel = ["nominal", "fair", "serious", "critical"].contains(level) ? level : "unknown"
        thermalTone = level == "critical" ? .alarm : level == "serious" ? .warning : .quiet
        keepsAwake = state.keepAwake == true
    }

    private static func isHot(_ state: MachineState) -> Bool { state.mode != "work" && state.reason == "heat" }

    private static func mode(_ state: MachineState) -> (String, MachineTone) {
        switch (state.mode, state.reason ?? "") {
        case ("work", _): return ("Working", .good)
        case ("hold", "heat"):
            // The agent slows running checks down before it stops them, and says so only in the detail (agent/machine/heat.go).
            let throttled = state.detail?.hasPrefix("heat: throttled") == true
            return throttled ? ("Overheated — checks slowed down", .alarm) : ("Overheated — no new checks", .warning)
        case ("hold", _): return ("Holding new checks", .warning)
        case (_, "heat"): return ("Overheated — checks stopped", .alarm)
        case (_, "lid-closed"): return ("Paused — lid closed", .warning)
        case (_, "battery"):
            return (state.batteryMinPercent.map { "Paused — battery below \($0) %" } ?? "Paused — battery low", .warning)
        case (_, "sleep"): return ("Paused — going to sleep", .warning)
        default: return ("Paused", .warning)
        }
    }
}
