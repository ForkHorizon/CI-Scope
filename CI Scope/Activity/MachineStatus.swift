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
    /// The limit that matters now, in words; nil when the agent does not tell.
    var limit: String?
    /// From this temperature the agent takes no new check.
    var holdC: Double?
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
        if let celsius = state.temperatureC { temperature = Self.shown(celsius, state) }
        if Self.isHot(state), let temperature { headline += " · \(temperature)" }
        temperatureTone = Self.temperatureTone(state) ?? .plain
        // While heat holds or stops the checks the number is at least as loud as the headline.
        if Self.isHot(state), temperatureTone != .alarm { temperatureTone = tone }
        holdC = state.heatHoldC
        limit = state.heatHoldC.map { "no new checks from \(Self.degrees($0))" }
        // Checks that are slowed down or stopped are about the other limit.
        if Self.isHot(state), tone == .alarm, let stop = state.heatStopC { limit = "checks slowed from \(Self.degrees(stop))" }
        let level = state.thermalLevel ?? ""
        thermalLevel = ["nominal", "fair", "serious", "critical"].contains(level) ? level : "unknown"
        thermalTone = level == "critical" ? .alarm : level == "serious" ? .warning : .quiet
        keepsAwake = state.keepAwake == true
    }

    private static func degrees(_ celsius: Double) -> String { String(format: "%.0f °C", celsius.rounded()) }

    /// The nearest whole degree, but never a limit that the temperature has not reached: the agent does not act on it yet.
    private static func shown(_ celsius: Double, _ state: MachineState) -> String {
        for limit in [state.heatHoldC, state.heatStopC] {
            if let limit, celsius < limit, celsius.rounded() >= limit { return degrees(limit - 1) }
        }
        return degrees(celsius)
    }

    /// Amber starts this many degrees below the hold limit.
    private static let warningMargin = 5.0

    /// By the limits in the file; nil when an older agent wrote none.
    private static func temperatureTone(_ state: MachineState) -> MachineTone? {
        guard let celsius = state.temperatureC, let hold = state.heatHoldC, let stop = state.heatStopC else { return nil }
        return celsius >= stop ? .alarm : celsius >= hold - warningMargin ? .warning : .plain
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
