// Our own notifications: a floating stack of cards in the top-right corner, shown even when the app is in the background.
import AppKit
import Combine
import SwiftUI

/// User-tunable notification behavior, stored in UserDefaults (edited in Settings).
enum ToastSettings {
    static let enabledKey = "toast.enabled"
    static let animationKey = "toast.animationSeconds"
    static let durationKey = "toast.displaySeconds"
    static let defaultAnimation = 0.45
    static let defaultDuration = 6.0

    static var enabled: Bool { UserDefaults.standard.object(forKey: enabledKey) as? Bool ?? true }
    static var animation: Double { UserDefaults.standard.object(forKey: animationKey) as? Double ?? defaultAnimation }
    static var duration: Double { UserDefaults.standard.object(forKey: durationKey) as? Double ?? defaultDuration }
}

struct Toast: Identifiable, Equatable {
    enum Kind { case queued, running, passed, failed, alert, info }

    var id = UUID()
    /// Cards with the same key replace each other in place (one card per project) instead of stacking.
    var key: String?
    /// Changes on every post, so a replaced card restarts its countdown.
    var revision = UUID()
    var kind: Kind
    var title: String
    var detail: String
    /// Screen to open when the card is clicked.
    var destination: WorkspaceTab

    /// Seconds on screen; alerts and failures stay longer than progress updates.
    let lifetime: Double

    init(kind: Toast.Kind, title: String, detail: String, destination: WorkspaceTab = .activity, key: String? = nil) {
        self.key = key
        self.kind = kind
        self.title = title
        self.detail = detail
        self.destination = destination
        lifetime = ToastSettings.duration * (kind == .alert || kind == .failed ? 1.6 : 1)
    }
}

@MainActor
final class ToastCenter: ObservableObject {
    static let shared = ToastCenter()

    static let width: CGFloat = 340
    static let cardHeight: CGFloat = 78
    static let gap: CGFloat = 10
    static let margin: CGFloat = 16
    /// Transparent room around the cards inside the window, so their glow is never cut off at the window edge.
    static let glow: CGFloat = 32
    private static let limit = 7

    @Published private(set) var toasts: [Toast] = []
    /// Set by the root view: brings the app forward and shows the screen a card points at.
    var onOpen: (WorkspaceTab) -> Void = { _ in }

    private var panel: NSPanel?

    /// `preview` shows the card even when notifications are switched off, so Settings can demonstrate the look.
    func post(_ toast: Toast, preview: Bool = false) {
        guard preview || ToastSettings.enabled else { return }
        if let key = toast.key, let index = toasts.firstIndex(where: { $0.key == key }) {
            // Same project already on screen: update that card where it is and restart its timer.
            var updated = toast
            updated.id = toasts[index].id
            toasts[index] = updated
        } else {
            toasts.insert(toast, at: 0)
        }
        if toasts.count > Self.limit { toasts.removeLast(toasts.count - Self.limit) }
        if toast.kind == .alert || toast.kind == .failed { NSSound(named: "Funk")?.play() }
        show()
    }

    func dismiss(_ id: Toast.ID) {
        toasts.removeAll { $0.id == id }
        // Let the card finish sliding out before the window shrinks around it.
        Task {
            try? await Task.sleep(for: .seconds(ToastSettings.animation + 0.05))
            layout()
        }
    }

    func open(_ toast: Toast) {
        dismiss(toast.id)
        NSApp.activate()
        onOpen(toast.destination)
    }

    private func show() {
        if panel == nil {
            let panel = NSPanel(contentRect: .zero, styleMask: [.borderless, .nonactivatingPanel], backing: .buffered, defer: false)
            panel.isOpaque = false
            panel.backgroundColor = .clear
            panel.hasShadow = false
            panel.level = .statusBar
            panel.hidesOnDeactivate = false
            panel.isMovable = false
            panel.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary]
            let host = NSHostingView(rootView: ToastStack(center: self))
            host.sizingOptions = []
            panel.contentView = host
            self.panel = panel
        }
        layout()
        panel?.orderFrontRegardless()
    }

    /// Sizes the window to exactly the visible cards so it never swallows clicks meant for what is underneath.
    private func layout() {
        guard let panel else { return }
        guard !toasts.isEmpty, let screen = NSScreen.main else {
            panel.orderOut(nil)
            return
        }
        let count = CGFloat(toasts.count)
        let height = count * Self.cardHeight + (count - 1) * Self.gap + 2 * Self.glow
        let area = screen.visibleFrame
        let frame = NSRect(
            x: area.maxX - Self.width - Self.margin - Self.glow, y: area.maxY - Self.margin + Self.glow - height,
            width: Self.width + 2 * Self.glow, height: height)
        panel.setFrame(frame, display: true)
    }
}
