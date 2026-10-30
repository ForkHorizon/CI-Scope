import Combine
import Foundation

enum GatePresence: Equatable {
    case installed
    case missing
    case unknown
}

/// Reads the default-branch local gate manifest. An unmerged install PR is not
/// installed, and an API failure is not evidence that a gate is missing.
@MainActor
final class GateMatrixViewModel: ObservableObject {
    @Published private(set) var manifestsByProject: [String: CIScopeManifest] = [:]
    @Published private(set) var unknownProjects: Set<String> = []
    @Published private(set) var isLoading = false

    private let service = ProjectCIService(config: DashboardConfig())

    func load(_ projects: [CIProject]) async {
        isLoading = true
        var manifests: [String: CIScopeManifest] = [:]
        var unknown: Set<String> = []
        for project in projects {
            let manifestResponse = await service.loadUnifiedManifest(for: project)
            manifests[project.id] = manifestResponse.value
            if manifestResponse.error != nil { unknown.insert(project.id) }
        }
        manifestsByProject = manifests
        unknownProjects = unknown
        isLoading = false
    }

    func presence(_ script: AutomationScript, projectID: String) -> GatePresence {
        Self.presence(script, manifest: manifestsByProject[projectID], lookupFailed: unknownProjects.contains(projectID))
    }

    static func presence(
        _ script: AutomationScript, manifest: CIScopeManifest?, lookupFailed: Bool
    ) -> GatePresence {
        let checkType = (script.defaultSeedID ?? script.id).replacingOccurrences(of: "-gate", with: "")
        if manifest?.checks.contains(where: { $0.type == checkType }) == true {
            return .installed
        }
        return lookupFailed ? .unknown : .missing
    }
}
