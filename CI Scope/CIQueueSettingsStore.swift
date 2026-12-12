import Foundation

/// The two settings the agent installer reads: the server URL and this Mac's machine ID.
struct CIQueueSettingsSnapshot {
    var serverURL: String
    var machineID: String
}

enum CIQueueSettingsStore {
    nonisolated static func snapshot(defaults: UserDefaults = .standard) -> CIQueueSettingsSnapshot {
        let machineIDKey = "ciScope.queue.machineID"
        let machineID = defaults.string(forKey: machineIDKey) ?? UUID().uuidString
        if defaults.string(forKey: machineIDKey) == nil {
            defaults.set(machineID, forKey: machineIDKey)
        }
        return CIQueueSettingsSnapshot(
            serverURL: defaults.string(forKey: "ciScope.queue.serverURL") ?? "",
            machineID: machineID
        )
    }
}
