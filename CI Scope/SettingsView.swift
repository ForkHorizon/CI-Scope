import AppKit
import SwiftUI

struct SettingsView: View {
    @AppStorage(ToastSettings.enabledKey) private var toastsEnabled = true
    @AppStorage(ToastSettings.animationKey) private var toastAnimation = ToastSettings.defaultAnimation
    @AppStorage(ToastSettings.durationKey) private var toastDuration = ToastSettings.defaultDuration
    @State private var message: String?
    @State private var isWorking = false

    var body: some View {
        ScrollView {
            VStack(alignment: .leading, spacing: 30) {
                notificationsSection
                websiteSection
                agentSection
                if let message {
                    Text(message)
                        .font(NothingTheme.small.monospaced())
                        .foregroundStyle(NothingTheme.inkDim)
                        .textSelection(.enabled)
                }
            }
            .padding(22)
            .toggleStyle(NothingToggleStyle())
        }
    }

    private var notificationsSection: some View {
        SettingsSection(title: "Notifications") {
            SettingsRow(title: "Show notifications", hint: "CI Scope's own cards in the corner of the screen, not macOS notifications") {
                Toggle("", isOn: $toastsEnabled).labelsHidden()
            }
            SettingsRow(title: "Animation", hint: "How long a card takes to slide in and out") {
                seconds($toastAnimation, range: 0.1...1.5, step: 0.05, digits: 2)
            }
            SettingsRow(title: "Stays on screen", hint: "Alerts and failures stay 60% longer") {
                seconds($toastDuration, range: 2...20, step: 1, digits: 0)
            }
            SettingsRow(title: "Preview", hint: "Shows a card with the current settings") {
                HStack(spacing: 8) {
                    Button("Check passed") {
                        ToastCenter.shared.post(
                            Toast(kind: .passed, title: "ForkHorizon/CI-Scope #184", detail: "All checks passed · 3f9a1c2"), preview: true)
                    }.buttonStyle(.pill)
                    Button("Alert") {
                        ToastCenter.shared.post(
                            Toast(
                                kind: .alert, title: "Protected files changed", detail: "ForkHorizon/CI-Scope · .github/workflows",
                                destination: .alerts), preview: true)
                    }.buttonStyle(.pillDanger)
                }
            }
        }
    }

    private func seconds(_ value: Binding<Double>, range: ClosedRange<Double>, step: Double, digits: Int) -> some View {
        HStack(spacing: 12) {
            Slider(value: value, in: range, step: step).frame(maxWidth: 180).pointerStyle(.link)
            Text(String(format: "%.\(digits)f s", value.wrappedValue)).font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim).frame(
                width: 52, alignment: .trailing)
        }
    }

    private var websiteSection: some View {
        SettingsSection(title: "Website") {
            SettingsRow(title: "CI Scope", hint: "Add projects and change protection here; Touch ID approves weakening") {
                Button("Open website") { NSWorkspace.shared.open(ServerLinks.site) }.buttonStyle(.pillPrimary)
            }
        }
    }

    private var agentSection: some View {
        SettingsSection(title: "Agent") {
            SettingsRow(title: "This Mac", hint: "Runs the checks for pull requests") {
                Button("Install / Restart", action: restartAgent).buttonStyle(.pillPrimary).disabled(isWorking)
            }
        }
    }

    private func restartAgent() {
        isWorking = true
        message = "Restarting the agent..."
        Task {
            do {
                let path = try await V2AgentLaunchManager(config: DashboardConfig())
                    .installOrUpdateLaunchAgent()
                message = "Agent installed at \(path)."
            } catch {
                message = error.localizedDescription
            }
            isWorking = false
        }
    }
}
