import Foundation

struct InstalledAutomationScript: Identifiable {
    let script: AutomationScript
    let check: CIScopeManifestCheck

    var id: String {
        "\(script.id):\(check.id)"
    }

    var state: ServiceState {
        .online
    }

    var title: String {
        script.title
    }

    var detail: String {
        "\(check.id) · \(check.type)"
    }
}

extension AutomationScript {
    func matchingGate(in snapshot: ProjectCISnapshot?) -> CIScopeManifestCheck? {
        guard let snapshot, let manifest = snapshot.gateManifest else { return nil }
        let type = (defaultSeedID ?? id).replacingOccurrences(of: "-gate", with: "")
        return manifest.checks.first { $0.type == type }
    }
}
