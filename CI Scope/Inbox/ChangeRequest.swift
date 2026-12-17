// A pull request's change to protected files that waits for the owner's decision (the website Inbox).
import Combine
import Foundation

struct ChangeRequest: Codable, Equatable, Identifiable {
    struct Item: Codable, Equatable {
        var path: String
        var kind: String
        var fingerprint: String?
        var previous: String?
    }

    var id: Int
    var repository: String
    var pullRequest: Int?
    var headSha: String
    /// "tests": an agent asks to edit existing tests (no pull request); nil or "protected": a pull request's protected files.
    var kind: String?
    /// Why the tests change, in the requester's words; only for kind "tests".
    var reason: String?
    var items: [Item]
    var status: String
    var createdAt: Int

    var isPending: Bool { status == "pending" }
    var isTestEdit: Bool { kind == "tests" }

    /// What the card is about: the pull request, or the test edit that has none.
    var title: String {
        if isTestEdit { return "Test edit" }
        return pullRequest.map { "PR #\($0)" } ?? "Commit \(headSha.prefix(7))"
    }
}

/// Lists with the read token (changes/open, no Touch ID); rejects through changes/decide (admin Basic auth).
struct ChangeRequestsClient {
    var baseURL = URL(string: "https://ci.forkhorizon.com/api/ci/v2")!
    var session: URLSession = .shared

    func list(readToken: String) async throws -> [ChangeRequest] {
        var request = URLRequest(url: baseURL.appendingPathComponent("changes/open"))
        request.setValue(readToken, forHTTPHeaderField: "x-ci-scope-config-token")
        let data = try await send(request)
        struct Reply: Decodable { var changes: [ChangeRequest] }
        do { return try JSONDecoder().decode(Reply.self, from: data).changes } catch { throw ProjectConfigError.malformedResponse }
    }

    /// Rejecting needs no signature; approving is signed with a passkey on the website, so the app never approves.
    func reject(id: Int, admin: (user: String, password: String)) async throws {
        var request = URLRequest(url: baseURL.appendingPathComponent("changes/decide"))
        request.httpMethod = "POST"
        request.setValue("application/json", forHTTPHeaderField: "content-type")
        authorize(&request, admin)
        request.httpBody = try JSONSerialization.data(withJSONObject: ["id": id, "decision": "reject"])
        _ = try await send(request)
    }

    private func authorize(_ request: inout URLRequest, _ admin: (user: String, password: String)) {
        request.setValue("Basic " + Data("\(admin.user):\(admin.password)".utf8).base64EncodedString(), forHTTPHeaderField: "authorization")
    }

    private func send(_ request: URLRequest) async throws -> Data {
        var request = request
        request.timeoutInterval = 30
        let (data, response) = try await session.data(for: request)
        let status = (response as? HTTPURLResponse)?.statusCode ?? 0
        guard (200..<300).contains(status) else {
            let code = (try? JSONSerialization.jsonObject(with: data) as? [String: Any])?["error"] as? String
            throw ProjectConfigError.server(status: status, code: code ?? "unknown")
        }
        return data
    }
}

// ponytail: loads on demand (tab open, Refresh, after Reject); listing needs no Touch ID, so polling could be added if wanted.
@MainActor
final class ChangeRequestMonitor: ObservableObject {
    @Published private(set) var requests: [ChangeRequest] = []
    @Published var message: String?
    /// True while the last refresh failed: `requests` is then what the app last saw, which the website may have moved on from.
    @Published private(set) var isStale = false

    var client = ChangeRequestsClient()
    var adminLogin: (String) async throws -> (user: String, password: String) = { reason in
        try await ServerAuthorizer.adminLogin(reason: reason)
    }

    /// Listing only reads, so it needs no Touch ID; only reject asks for the admin login.
    var readToken: () async throws -> String = { try await ServerAuthorizer.configReadToken() }

    var pending: [ChangeRequest] { requests.filter(\.isPending) }

    /// Pending requests grouped by repository, repositories in alphabetical order.
    var pendingByRepository: [(repository: String, requests: [ChangeRequest])] {
        Dictionary(grouping: pending, by: \.repository).sorted { $0.key.lowercased() < $1.key.lowercased() }
            .map { (repository: $0.key, requests: $0.value.sorted { $0.createdAt < $1.createdAt }) }
    }

    func refresh() async {
        do {
            requests = try await client.list(readToken: try await readToken())
            message = nil
            isStale = false
        } catch {
            message = error.localizedDescription
            isStale = true
        }
    }

    func reject(_ request: ChangeRequest) async {
        do {
            try await client.reject(
                id: request.id, admin: try await adminLogin("reject the change to protected files in \(request.repository)"))
            await refresh()
        } catch {
            message = error.localizedDescription
        }
    }
}
