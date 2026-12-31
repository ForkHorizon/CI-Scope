// Fetches the recent gate jobs (the agent's task list) from the CI Scope server.
import Foundation

struct GateJob: Decodable, Equatable, Identifiable {
    struct Report: Decodable, Equatable {
        var status: String
        var summary: String
        var completedAt: Int?
        var thermal: Thermal?
    }

    /// One gate: waiting, running (with its live step), passed or failed.
    struct Gate: Decodable, Equatable, Identifiable {
        var id: String
        var state: String
        var step: String?
        var current: Int?
        var total: Int?
        /// Part of `total` is a remembered count, not one the test runner listed: shown as "≈total".
        var approx: Bool?
        var detail: String?

        /// What the gate is doing right now, count first so a long name cannot hide it: "[3/40] pytest · tests/test_a.py::test_b".
        var live: String {
            guard state == "running" else { return "" }
            let done = current ?? 0
            let whole = approx == true ? "≈\(total ?? 0)" : "\(total ?? 0)"
            let count: String? = (total ?? 0) > 0 ? "[\(done)/\(whole)]" : done > 0 ? "[\(done)]" : nil
            return [count, step, detail].compactMap { $0 }.filter { !$0.isEmpty }.joined(separator: " · ")
        }
    }

    var id: String
    var repository: String
    var pullRequest: Int
    var headSha: String
    var status: String
    var attempts: Int
    var createdAt: Int
    var updatedAt: Int
    /// When the agent took the job (ms); absent from older servers and before the first claim.
    var leasedAt: Int?
    var report: Report?
    /// Every gate of a running job and what it is doing now; absent before the gates start and once the job is done.
    var progress: [Gate]?
    /// What the agent says it is doing right now (the check it just started); absent when idle or finished.
    var activity: String?
    /// Why the Mac gave this queued job back; absent once it runs again.
    var waitingFor: String?
    /// How often the Mac gave the job back; absent from older servers.
    var returns: Int?
    var lastReturn: Return?

    /// "check 3 of 12": where the running check sits in the project's list, for gates that report no test count.
    var position: String? {
        guard let gates = progress, let at = gates.firstIndex(where: { $0.state == "running" }) else { return nil }
        return "check \(at + 1) of \(gates.count)"
    }

    /// Unfinished tasks first, the one queued earliest on top, so a row never jumps when its progress changes;
    /// finished ones follow, newest result first.
    static func listOrder(_ a: GateJob, _ b: GateJob) -> Bool {
        if a.isActive != b.isActive { return a.isActive }
        return a.isActive ? a.createdAt < b.createdAt : a.updatedAt > b.updatedAt
    }

    /// Where the ticking timer starts: when the agent took the job, so time spent in the queue is not counted as running.
    var timerStart: Int { status == "queued" ? createdAt : leasedAt ?? createdAt }

    /// Queued, leased or running: the agent still owes this one an answer.
    var isActive: Bool { ["queued", "leased", "running"].contains(status) }

    var label: String {
        switch status {
        case "queued": "Waiting"
        case "leased", "running": "Running"
        case "succeeded": "Passed"
        case "failed": "Failed"
        case "cancelled": "Cancelled"
        default: status.capitalized
        }
    }
}

/// Talks to ci.forkhorizon.com's /api/ci/v2/local-gates/jobs (CI-Scope-Web local-gate-jobs-ingress.ts).
struct GateJobsClient {
    var url = URL(string: "https://ci.forkhorizon.com/api/ci/v2/local-gates/jobs")!
    var session: URLSession = .shared

    func fetch(readToken: String) async throws -> GateJobsReply {
        var request = URLRequest(url: url)
        request.timeoutInterval = 15
        request.setValue(readToken, forHTTPHeaderField: "x-ci-scope-config-token")
        let (data, response) = try await session.data(for: request)
        let code = (response as? HTTPURLResponse)?.statusCode ?? 0
        // An older server has no such route and answers with its plain-text admin login challenge (401), not JSON.
        let isJSON = (response as? HTTPURLResponse)?.value(forHTTPHeaderField: "content-type")?.contains("json") == true
        guard code == 200 else { throw (code == 404 || (code == 401 && !isJSON)) ? GateJobsError.serverTooOld : GateJobsError.http(code) }
        return try JSONDecoder().decode(GateJobsReply.self, from: data)
    }
}

enum GateJobsError: LocalizedError {
    case http(Int)
    case serverTooOld

    var errorDescription: String? {
        switch self {
        case .serverTooOld: "The server has no task list yet: deploy the newer CI-Scope-Web to the VPS."
        case .http(let code): "The server answered the task list with HTTP \(code)."
        }
    }
}
