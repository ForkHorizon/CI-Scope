// Live-feed building blocks: rows that react and flash on arrival, fresh-id tracking, the animated job status dot.
import SwiftUI

/// Hairline row that reacts to the pointer (wash, bar and nudge) and can flash once when it arrives live.
struct NothingRow: ViewModifier {
    var fresh = false
    var tint: Color = NothingTheme.ink
    /// Any change of this value (a job's status, say) flashes the row once, like a live arrival.
    var changeToken = ""
    @State private var hovering = false
    @State private var flash = false

    func body(content: Content) -> some View {
        content
            .padding(.leading, hovering ? 10 : 0)
            .padding(.vertical, 9)
            .background { Rectangle().fill(hovering ? Color.white.opacity(0.045) : tint.opacity(flash ? 0.28 : 0)) }
            .overlay(alignment: .bottom) { Rectangle().fill(NothingTheme.line).frame(height: 1) }
            .overlay(alignment: .leading) {
                Capsule().fill(NothingTheme.ink).frame(width: 2).padding(.vertical, 9)
                    .opacity(hovering ? 1 : 0).scaleEffect(y: hovering ? 1 : 0.2)
            }
            .contentShape(Rectangle())
            .onHover { hovering = $0 }
            .animation(.smooth(duration: 0.2), value: hovering)
            .task(id: fresh) { if fresh { await lightUp() } }
            .onChange(of: changeToken) { Task { await lightUp() } }
    }

    private func lightUp() async {
        flash = true
        try? await Task.sleep(for: .milliseconds(60))
        withAnimation(.easeOut(duration: 1.6)) { flash = false }
    }
}

/// Remembers which ids were already on screen so rows that arrive later can flash once.
struct FreshSet<ID: Hashable> {
    private var known: Set<ID>?
    private(set) var fresh: Set<ID> = []

    var isSeeded: Bool { known != nil }

    mutating func seed(_ ids: [ID]) { known = Set(ids) }

    mutating func update(_ ids: [ID]) {
        let current = Set(ids)
        if let known { fresh = current.subtracting(known) }
        known = current
    }
}

/// A job's state as a dot with its own rhythm: waiting breathes, claimed pulses a ring, running spins an arc.
struct JobDot: View {
    let status: String
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    var body: some View {
        ZStack {
            switch status {
            case "queued":
                if reduceMotion {
                    Circle().fill(NothingTheme.amber)
                } else {
                    Loop(period: 2.6) { phase in
                        let wave = 0.5 - 0.5 * cos(phase * 2 * .pi)
                        Circle().fill(NothingTheme.amber).opacity(0.35 + 0.65 * wave).scaleEffect(0.8 + 0.3 * wave)
                    }
                }
            case "leased":
                Circle().fill(NothingTheme.amber)
                if !reduceMotion {
                    Loop(period: 1.1) { phase in
                        Circle().stroke(NothingTheme.amber, lineWidth: 1).scaleEffect(1 + phase * 1.4).opacity(0.8 * (1 - phase))
                    }
                }
            case "running":
                Circle().stroke(NothingTheme.lineStrong, lineWidth: 1.5)
                if reduceMotion {
                    Circle().fill(NothingTheme.amber).frame(width: 4, height: 4)
                } else {
                    Loop(period: 0.8) { phase in
                        Circle().trim(from: 0, to: 0.3).stroke(NothingTheme.amber, style: StrokeStyle(lineWidth: 1.5, lineCap: .round))
                            .rotationEffect(.degrees(phase * 360))
                    }
                }
            case "succeeded": Circle().fill(NothingTheme.green)
            case "failed": Circle().fill(NothingTheme.red)
            default: Circle().stroke(NothingTheme.lineStrong, lineWidth: 1)
            }
        }
        .frame(width: 9, height: 9)
        .id(status)
        .transition(.opacity)
        .animation(.smooth(duration: 0.3), value: status)
    }
}

/// Endless looping value 0..<1 driven by the clock. Unlike `repeatForever` animations it never leaks into the layout transactions around it.
struct Loop<Content: View>: View {
    let period: Double
    @ViewBuilder var content: (Double) -> Content

    var body: some View {
        TimelineView(.animation) { context in
            content(context.date.timeIntervalSinceReferenceDate.truncatingRemainder(dividingBy: period) / period)
        }
    }
}
