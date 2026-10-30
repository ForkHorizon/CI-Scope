import Foundation

extension ProjectCIService {
    func loadLocalRunner(for _: CIProject) async -> ProjectLocalRunnerStatus {
        guard let result = await loadV2Status() else {
            return ProjectLocalRunnerStatus(
                state: .warning,
                summary: "Mac Agent status unavailable",
                detail: "VPS control plane is not configured."
            )
        }
        switch result {
        case .available(let projection):
            let connected = projection.processAlive && projection.serverConnected
            return ProjectLocalRunnerStatus(
                state: projection.readyToClaim ? .online : (connected ? .warning : .offline),
                summary: projection.readyToClaim ? "Mac Agent Ready" :
                    (projection.draining ? "Mac Agent Draining" :
                        (projection.processAlive ? "Mac Agent Active" : "Mac Agent Offline")),
                detail: projection.state ??
                    (projection.serverConnected ? "Connected to VPS queue" : "Disconnected from VPS queue")
            )
        case .unavailable(let error):
            return ProjectLocalRunnerStatus(
                state: .warning,
                summary: "Mac Agent status unavailable",
                detail: error
            )
        }
    }
}
