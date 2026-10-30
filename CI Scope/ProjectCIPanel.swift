import AppKit
import SwiftUI

struct ProjectCIPanel: View {
    let project: CIProject
    let snapshot: ProjectCISnapshot?
    let isLoading: Bool
    let liveJobs: [RunnerWorkItem]
    let scripts: [AutomationScript]
    let isV2Managed: Bool
    @ObservedObject var v2Control: V2ClientControlSession
    let removalSnapshot: (AutomationScript) -> AutomationScriptInstallSnapshot
    let onAttachToRunner: () -> Void
    let onRemoveScript: (AutomationScript) -> Void
    @ObservedObject var installViewModel: AutomationScriptInstallViewModel

    var body: some View {
        PanelShell(title: "Gate Status", icon: "point.3.connected.trianglepath.dotted") {
            ScrollView {
                VStack(alignment: .leading, spacing: 10) {
                    HStack(spacing: 10) {
                        ZStack {
                            RoundedRectangle(cornerRadius: 7)
                                .fill(Color.accentColor.opacity(0.14))
                            Image(systemName: "folder.badge.gearshape")
                                .font(.system(size: 16, weight: .semibold))
                                .foregroundStyle(Color.accentColor)
                        }
                        .frame(width: 36, height: 36)

                        VStack(alignment: .leading, spacing: 2) {
                            Text(project.title)
                                .font(.system(size: 17, weight: .semibold))
                                .lineLimit(1)
                            Text(project.repositorySlug)
                                .font(.caption)
                                .foregroundStyle(.secondary)
                                .lineLimit(1)
                                .truncationMode(.middle)
                        }

                        Spacer()

                        HStack(spacing: 6) {
                            Button {
                                copySSHURL()
                            } label: {
                                Label("Copy SSH", systemImage: "doc.on.doc")
                                    .font(.caption.weight(.semibold))
                                    .padding(.horizontal, 8)
                                    .frame(height: 28)
                                    .background(Color.secondary.opacity(0.08))
                                    .clipShape(RoundedRectangle(cornerRadius: 6))
                            }
                            .buttonStyle(.plain)
                            .help("Copy SSH URL")

                            Button {
                                openGitHubRepository()
                            } label: {
                                Label("GitHub", systemImage: "arrow.up.right.square")
                                    .font(.caption.weight(.semibold))
                                    .padding(.horizontal, 8)
                                    .frame(height: 28)
                                    .background(Color.secondary.opacity(0.08))
                                    .clipShape(RoundedRectangle(cornerRadius: 6))
                            }
                            .buttonStyle(.plain)
                            .help("Open GitHub repository")
                        }

                        if isLoading {
                            ProgressView()
                                .controlSize(.small)
                        } else {
                            StatusDot(state: snapshot?.state ?? .unknown)
                        }
                    }

                    LazyVGrid(columns: projectInfoColumns, spacing: 8) {
                        LimitedStatusRow(
                            title: "Repository", value: project.remoteURL, icon: "link", state: .online)
                        LimitedStatusRow(
                            title: "Gate Checks", value: ciSummary, icon: "checkmark.seal",
                            state: snapshot?.state ?? .unknown)
                        LimitedStatusRow(
                            title: "CI mode", value: ciModeSummary, icon: "square.stack.3d.up",
                            state: ciModeState)
                        LimitedStatusRow(
                            title: "Mac Agent", value: localRunnerSummary, icon: "desktopcomputer",
                            state: snapshot?.localRunner.state ?? .unknown)
                        runnerAccessRow
                        if V2ClientFeature.statusAdapterEnabled() {
                            v2StatusRow
                        }
                        if v2Control.isV2ControlVisible {
                            v2ControlRow
                        }
                    }

                    HStack {
                        RecommendedGatesButton(
                            project: project,
                            scripts: scripts,
                            isInstalled: { $0.matchingGate(in: snapshot) != nil },
                            installViewModel: installViewModel
                        )
                        Spacer()
                    }

                    if let error = snapshot?.gateManifestError {
                        ErrorBox(text: "Gate manifest: \(error)")
                    }

                    if let error = snapshot?.error {
                        ErrorBox(text: error)
                    }

                    if !liveJobs.isEmpty {
                        ProjectLiveWorkSection(items: liveJobs)
                    }

                    if !installedScripts.isEmpty {
                        ProjectScriptRemovalList(
                            installedScripts: installedScripts,
                            snapshot: removalSnapshot,
                            onRemove: onRemoveScript
                        )
                    }

                    if let snapshot, !snapshot.runs.isEmpty {
                        ProjectRunList(runs: snapshot.runs)
                    }

                    if snapshot?.error == nil, snapshot?.runs.isEmpty != false, !isLoading
                    {
                        EmptyState(icon: "checkmark.seal", text: "No gate checks yet")
                    }
                }
                .padding(12)
            }
        }
    }

    var ciSummary: String {
        guard let snapshot else {
            return isLoading ? "Loading" : "Not loaded"
        }
        if let error = snapshot.error, !error.isEmpty {
            if snapshot.runs.isEmpty {
                return "Error"
            }
            return "\(snapshot.runs.count) check runs · partial"
        }
        if snapshot.runs.isEmpty {
            return "No gate checks yet"
        }
        return "\(snapshot.runs.count) check runs"
    }

    var ciModeSummary: String {
        if let count = snapshot?.gateManifest?.checks.count {
            return "Local manifest · \(count) gates"
        }
        if snapshot?.gateManifestError != nil { return "Manifest unavailable" }
        return "No local manifest"
    }

    var ciModeState: ServiceState {
        if snapshot?.gateManifest != nil { return .online }
        if snapshot?.gateManifestError != nil { return .warning }
        return .unknown
    }

    var installedScripts: [InstalledAutomationScript] {
        guard snapshot != nil else { return [] }

        let matches = scripts.compactMap { script -> InstalledAutomationScript? in
            guard let check = script.matchingGate(in: snapshot) else { return nil }
            return InstalledAutomationScript(script: script, check: check)
        }
        return matches
    }

    var projectInfoColumns: [GridItem] {
        [
            GridItem(.flexible(), spacing: 8),
            GridItem(.flexible(), spacing: 8),
        ]
    }

    var localRunnerSummary: String {
        guard let runner = snapshot?.localRunner else {
            return isLoading ? "Checking" : "Not loaded"
        }
        if runner.detail == "-" || runner.detail.isEmpty {
            return runner.summary
        }
        if runner.summary.hasPrefix("Registered to") {
            return runner.summary
        }
        return "\(runner.summary) · \(runner.detail)"
    }

    var sshURL: String {
        "git@github.com:\(project.repositorySlug).git"
    }

    var githubURL: URL {
        URL(string: "https://github.com/\(project.repositorySlug)")!
    }

    func copySSHURL() {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(sshURL, forType: .string)
    }

    func openGitHubRepository() {
        NSWorkspace.shared.open(githubURL)
    }
}
