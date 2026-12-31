// What the server says about a Mac that paused: the jobs it gave back, why the queue waits, and how hot a check ran.
import Foundation

/// The reply of /local-gates/jobs.
struct GateJobsReply: Decodable, Equatable {
    /// Set while the Mac last reported itself paused; absent from older servers.
    struct AgentPause: Decodable, Equatable {
        var reason: String
    }

    var recent: [GateJob]
    var agentPause: AgentPause?

    private enum CodingKeys: CodingKey { case recent, agentPause }

    init(from decoder: Decoder) throws {
        let body = try decoder.container(keyedBy: CodingKeys.self)
        recent = try body.decodeIfPresent([GateJob].self, forKey: .recent) ?? []
        // Only an explanation: one the app cannot read must not cost the task list.
        agentPause = try? body.decodeIfPresent(AgentPause.self, forKey: .agentPause)
    }
}

extension GateJob {
    /// The last time the Mac gave this job back.
    struct Return: Decodable, Equatable {
        var reason: String
    }

    /// Why the Mac cannot work, in the words of the server's GitHub check.
    static func pauseText(_ reason: String) -> String {
        switch reason {
        case "lid-closed": "the lid is closed"
        case "battery": "the battery is below its threshold"
        case "heat": "the Mac is too hot"
        case "sleep": "the Mac went to sleep"
        default: reason
        }
    }

    /// Why a queued job has not started: the Mac gave it back, the Mac is paused, the agent is busy with other checks,
    /// or it has not asked for new work yet.
    func waitingReason(agentPause: GateJobsReply.AgentPause?, running: Int) -> String {
        if let waitingFor { return "Paused by the Mac: \(Self.pauseText(waitingFor))" }
        if let agentPause { return "Waiting for the Mac: \(Self.pauseText(agentPause.reason))" }
        guard running > 0 else { return "Waiting for the agent to pick it up" }
        return "Behind \(running) running check\(running == 1 ? "" : "s") on the agent"
    }

    /// "paused by the Mac 2× (last: lid closed) · max 97 °C · thermal level serious"; nil when there is nothing to tell.
    var machineHistory: String? {
        var parts: [String] = []
        if let returns, returns > 0 {
            let last = lastReturn.map { " (last: \($0.reason.replacingOccurrences(of: "-", with: " ")))" } ?? ""
            parts.append("paused by the Mac \(returns)×\(last)")
        }
        if !isActive, let thermal = report?.thermal {
            if let maxC = thermal.maxC { parts.append("max \(maxC) °C") }
            if ["serious", "critical"].contains(thermal.maxLevel) { parts.append("thermal level \(thermal.maxLevel)") }
        }
        return parts.isEmpty ? nil : parts.joined(separator: " · ")
    }
}

extension GateJob.Report {
    /// The Mac's maximum during the check; `maxC` is absent when no temperature could be read.
    struct Thermal: Decodable, Equatable {
        var maxC: Int?
        var maxLevel: String
    }
}
