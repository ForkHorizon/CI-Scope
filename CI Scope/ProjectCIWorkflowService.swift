import Foundation

private final class ProjectCIResponseCache {
    static let shared = ProjectCIResponseCache()

    private let lock = NSLock()
    private var auth: (storedAt: Date, value: GitHubAuthSnapshot)?
    private var runs: [String: (storedAt: Date, value: LoadResponse<[GitHubRun]>)] = [:]

    func cachedAuth(maxAge: TimeInterval) -> GitHubAuthSnapshot? {
        locked {
            guard let auth, Date().timeIntervalSince(auth.storedAt) <= maxAge else { return nil }
            return auth.value
        }
    }

    func storeAuth(_ value: GitHubAuthSnapshot) {
        locked {
            auth = (Date(), value)
        }
    }

    func cachedRuns(slug: String, maxAge: TimeInterval) -> LoadResponse<[GitHubRun]>? {
        locked {
            guard let cached = runs[slug.lowercased()],
                Date().timeIntervalSince(cached.storedAt) <= maxAge
            else { return nil }
            return cached.value
        }
    }

    func storeRuns(_ value: LoadResponse<[GitHubRun]>, slug: String) {
        locked {
            runs[slug.lowercased()] = (Date(), value)
        }
    }

    func invalidateRuns(slug: String) {
        locked { runs[slug.lowercased()] = nil }
    }

    private func locked<Value>(_ body: () -> Value) -> Value {
        lock.lock()
        defer { lock.unlock() }
        return body()
    }
}

extension ProjectCIService {
    static func invalidateRunsCache(forRepositorySlug slug: String) {
        ProjectCIResponseCache.shared.invalidateRuns(slug: slug)
    }

    func loadAuthStatus() async -> GitHubAuthSnapshot {
        if let cached = ProjectCIResponseCache.shared.cachedAuth(maxAge: 900) {
            return cached
        }
        let command = "NO_COLOR=1 gh auth status -h github.com"
        let result = await ShellClient.run(command, timeout: 10, config: config)
        let detail = sanitizeAuthOutput(
            trimmedError(result.output, fallback: "GitHub CLI auth status is unavailable."))
        let account = accountName(from: detail)

        if result.exitCode == 0 {
            let snapshot = GitHubAuthSnapshot(
                state: .online,
                account: account ?? "-",
                summary: account.map { "Authenticated as \($0)" } ?? "Authenticated",
                detail: nil
            )
            ProjectCIResponseCache.shared.storeAuth(snapshot)
            return snapshot
        }

        let snapshot = GitHubAuthSnapshot(
            state: .offline,
            account: account ?? "-",
            summary: "Authentication failed",
            detail: detail
        )
        ProjectCIResponseCache.shared.storeAuth(snapshot)
        return snapshot
    }

    func loadRuns(for project: CIProject, forceRefresh: Bool = false) async -> LoadResponse<
        [GitHubRun]
    > {
        if !forceRefresh,
            let cached = ProjectCIResponseCache.shared.cachedRuns(
                slug: project.repositorySlug, maxAge: 60)
        {
            return cached
        }
        if let pause = await GitHubRateLimitGate.shared.activePause() {
            let when = pause.until.formatted(date: .omitted, time: .shortened)
            return LoadResponse(error: "\(pause.reason). Retrying after \(when).")
        }
        let pullsCommand = """
            gh api --cache 60s \(quoted("repos/\(project.repositorySlug)/pulls?state=open&sort=updated&direction=desc&per_page=3"))
            """
        let pullsResult = await ShellClient.run(pullsCommand, timeout: 15, config: config)
        await GitHubRateLimitGate.shared.note(result: pullsResult, config: config)
        guard pullsResult.exitCode == 0, let pullsData = pullsResult.output.data(using: .utf8) else {
            let response = LoadResponse<[GitHubRun]>(
                error: trimmedError(pullsResult.output, fallback: "Failed to load open pull requests."))
            ProjectCIResponseCache.shared.storeRuns(response, slug: project.repositorySlug)
            return response
        }

        do {
            let pullRequests = try JSONDecoder().decode([GitHubPullRequestHead].self, from: pullsData)
            var runs: [GitHubRun] = []
            var errors: [String] = []
            for pullRequest in pullRequests where Self.isCommitSHA(pullRequest.head.sha) {
                if await GitHubRateLimitGate.shared.isPaused() {
                    errors.append("GitHub rate limit paused Check Runs refresh.")
                    break
                }
                let checkCommand = """
                    gh api --cache 60s \(quoted("repos/\(project.repositorySlug)/commits/\(pullRequest.head.sha)/check-runs?per_page=100"))
                    """
                let checkResult = await ShellClient.run(checkCommand, timeout: 15, config: config)
                await GitHubRateLimitGate.shared.note(result: checkResult, config: config)
                guard checkResult.exitCode == 0,
                      let checkData = checkResult.output.data(using: .utf8) else {
                    errors.append("Check Runs unavailable for PR #\(pullRequest.number).")
                    continue
                }
                do {
                    let checkRuns = try JSONDecoder().decode(GitHubCheckRunsResponse.self, from: checkData)
                    runs.append(contentsOf: checkRuns.checkRuns.map {
                        $0.projectRun(pullRequest: pullRequest, repositorySlug: project.repositorySlug)
                    })
                } catch {
                    errors.append("Unable to decode Check Runs for PR #\(pullRequest.number).")
                }
            }
            let uniqueRuns = Dictionary(runs.map { ($0.databaseId, $0) }, uniquingKeysWith: { first, _ in first })
            let sortedRuns = uniqueRuns.values.sorted { $0.createdAt > $1.createdAt }
            let response = LoadResponse(value: sortedRuns, error: errors.isEmpty ? nil : errors.joined(separator: "\n"))
            ProjectCIResponseCache.shared.storeRuns(response, slug: project.repositorySlug)
            return response
        } catch {
            let response = LoadResponse<[GitHubRun]>(error: error.localizedDescription)
            ProjectCIResponseCache.shared.storeRuns(response, slug: project.repositorySlug)
            return response
        }
    }

    private static func isCommitSHA(_ value: String) -> Bool {
        (value.count == 40 || value.count == 64)
            && value.unicodeScalars.allSatisfy { CharacterSet(charactersIn: "0123456789abcdefABCDEF").contains($0) }
    }

    func state(runs: [GitHubRun]) -> ServiceState {
        guard let latestRun = runs.first else {
            return .unknown
        }

        if latestRun.status != "completed" {
            return .warning
        }

        return latestRun.conclusion == "success" ? .online : .offline
    }
}
