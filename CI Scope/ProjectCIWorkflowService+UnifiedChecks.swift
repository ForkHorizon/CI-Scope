import Foundation

extension ProjectCIService {
    func loadUnifiedManifest(for project: CIProject) async -> LoadResponse<CIScopeManifest> {
        let command = """
            gh api --cache 60s -H 'Accept: application/vnd.github.raw+json' \(quoted("repos/\(project.repositorySlug)/contents/.ci-scope.json"))
            """
        let result = await ShellClient.run(command, timeout: 15, config: config)
        await GitHubRateLimitGate.shared.note(result: result, config: config)
        if result.exitCode != 0 {
            if result.output.contains("HTTP 404") || result.output.contains("Not Found") {
                return LoadResponse()
            }
            return LoadResponse(error: "Unable to read .ci-scope.json.")
        }
        guard let data = result.output.data(using: .utf8) else {
            return LoadResponse(error: "Unable to decode .ci-scope.json.")
        }
        do {
            return LoadResponse(value: try CIScopeManifest.decode(data))
        } catch {
            return LoadResponse(error: error.localizedDescription)
        }
    }
}
