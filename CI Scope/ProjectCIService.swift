import Foundation

struct ProjectCIService {
    let config: DashboardConfig

    func loadSnapshot(for project: CIProject, forceRefresh: Bool = false) async -> ProjectCISnapshot {
        async let authResult = loadAuthStatus()
        async let runsResult = loadRuns(for: project, forceRefresh: forceRefresh)
        async let manifestResult = loadUnifiedManifest(for: project)
        async let localRunnerResult = loadLocalRunner(for: project)
        async let v2StatusResult = loadV2Status()

        let authResponse = await authResult
        let runResponse = await runsResult
        let manifestResponse = await manifestResult
        let localRunnerResponse = await localRunnerResult
        let v2StatusResponse = await v2StatusResult

        var snapshot = ProjectCISnapshot()
        snapshot.localRunner = localRunnerResponse
        snapshot.v2Status = v2StatusResponse?.projection
        snapshot.v2StatusError = v2StatusResponse?.error
        snapshot.runs = runResponse.value ?? []
        snapshot.gateManifest = manifestResponse.value
        snapshot.gateManifestError = manifestResponse.error
        snapshot.refreshedAt = Date()

        var errors = [runResponse.error].compactMap { $0 }
        if !errors.isEmpty {
            if authResponse.state == .offline, let detail = authResponse.detail {
                errors.insert("GitHub CLI auth:\n\(detail)", at: 0)
            }
            snapshot.state = snapshot.runs.isEmpty ? .offline : .warning
            snapshot.error = errors.joined(separator: "\n\n")
            return snapshot
        }

        snapshot.state = state(runs: snapshot.runs)
        return snapshot
    }

    func loadV2Status() async -> V2ClientStatusResult? {
        guard let adapter = V2ClientStatusAdapter.configured() else { return nil }
        return await adapter.status()
    }
}
