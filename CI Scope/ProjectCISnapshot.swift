import Foundation

struct ProjectCISnapshot {
    var state: ServiceState = .unknown
    var localRunner = ProjectLocalRunnerStatus()
    var v2Status: V2ClientStatusProjection?
    var v2StatusError: String?
    var runs: [GitHubRun] = []
    var gateManifest: CIScopeManifest?
    var gateManifestError: String?
    var error: String?
    var refreshedAt = Date()
}
