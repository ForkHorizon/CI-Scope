// The toast cards themselves: the stack, one card with its countdown, and the status glyph.
import SwiftUI

struct ToastStack: View {
    @ObservedObject var center: ToastCenter
    @AppStorage(ToastSettings.animationKey) private var animation = ToastSettings.defaultAnimation

    var body: some View {
        VStack(spacing: ToastCenter.gap) {
            ForEach(center.toasts) { toast in
                ToastCard(toast: toast, center: center)
                    .transition(
                        .asymmetric(
                            insertion: .move(edge: .trailing).combined(with: .opacity),
                            removal: .move(edge: .trailing).combined(with: .opacity)
                        ))
            }
            Spacer(minLength: 0)
        }
        .padding(ToastCenter.glow)
        .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .top)
        .animation(.spring(duration: max(0.05, animation), bounce: 0.25), value: center.toasts)
    }
}

private struct ToastCard: View {
    let toast: Toast
    let center: ToastCenter
    @State private var hovering = false
    @State private var remaining: Double
    @State private var drag: CGFloat = 0
    @Environment(\.accessibilityReduceMotion) private var reduceMotion

    init(toast: Toast, center: ToastCenter) {
        self.toast = toast
        self.center = center
        _remaining = State(initialValue: toast.lifetime)
    }

    var body: some View {
        HStack(alignment: .top, spacing: 12) {
            ToastGlyph(kind: toast.kind).padding(.top, 2)
            VStack(alignment: .leading, spacing: 3) {
                Text(label).font(.system(size: 10, design: .monospaced)).tracking(1.4).textCase(.uppercase).foregroundStyle(tint)
                Text(toast.title).font(NothingTheme.body.weight(.semibold)).foregroundStyle(NothingTheme.ink).lineLimit(1)
                Text(toast.detail).font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim).lineLimit(1).truncationMode(.middle)
            }
            Spacer(minLength: 0)
        }
        .padding(.horizontal, 14)
        .padding(.vertical, 12)
        .frame(width: ToastCenter.width, height: ToastCenter.cardHeight, alignment: .topLeading)
        .background(Color(white: hovering ? 0.08 : 0.045), in: RoundedRectangle(cornerRadius: 16))
        .overlay(alignment: .bottom) { timer }
        .clipShape(RoundedRectangle(cornerRadius: 16))
        .overlay(RoundedRectangle(cornerRadius: 16).stroke(hovering ? tint.opacity(0.9) : NothingTheme.lineStrong, lineWidth: 1))
        .overlay(alignment: .topTrailing) { close }
        .shadow(color: tint.opacity(hovering ? 0.26 : 0.1), radius: hovering ? 16 : 10, y: 6)
        .scaleEffect(hovering ? 1.02 : 1)
        .offset(x: drag)
        .opacity(1 - Double(max(0, drag)) / 260)
        .contentShape(RoundedRectangle(cornerRadius: 16))
        .onTapGesture { center.open(toast) }
        .gesture(
            DragGesture(minimumDistance: 6)
                .onChanged { drag = max(0, $0.translation.width) }
                .onEnded { value in
                    if value.translation.width > 70 {
                        center.dismiss(toast.id)
                    } else {
                        withAnimation(.spring(duration: 0.3, bounce: 0.3)) { drag = 0 }
                    }
                }
        )
        .onHover { hovering = $0 }
        .pointerStyle(.link)
        .animation(.smooth(duration: 0.2), value: hovering)
        .onChange(of: toast.revision) { remaining = toast.lifetime }
        .task {
            // Counts down only while the pointer is away, so a card you are reading never vanishes.
            while remaining > 0 {
                try? await Task.sleep(for: .milliseconds(50))
                if Task.isCancelled { return }
                if !hovering && drag == 0 { remaining -= 0.05 }
            }
            center.dismiss(toast.id)
        }
    }

    private var timer: some View {
        GeometryReader { proxy in
            Rectangle().fill(tint.opacity(0.7)).frame(width: proxy.size.width * max(0, remaining / toast.lifetime), height: 2)
                .animation(.linear(duration: 0.05), value: remaining)
        }
        .frame(height: 2)
        .opacity(reduceMotion ? 0 : 1)
    }

    private var close: some View {
        Button {
            center.dismiss(toast.id)
        } label: {
            Image(systemName: "xmark").font(.system(size: 9, weight: .bold)).foregroundStyle(NothingTheme.inkDim).frame(
                width: 22, height: 22
            )
            .background(Color.white.opacity(0.08), in: Circle())
        }
        .buttonStyle(.plain)
        .padding(8)
        .opacity(hovering ? 1 : 0)
        .scaleEffect(hovering ? 1 : 0.6)
    }

    private var tint: Color {
        switch toast.kind {
        case .queued, .running: NothingTheme.amber
        case .passed: NothingTheme.green
        case .failed, .alert: NothingTheme.red
        case .info: NothingTheme.ink
        }
    }

    private var label: String {
        switch toast.kind {
        case .queued: "Queued"
        case .running: "Running"
        case .passed: "Passed"
        case .failed: "Failed"
        case .alert: "Security alert"
        case .info: "CI Scope"
        }
    }
}

/// Status glyph: hollow dot for queued, spinning arc while running, filled circle with a mark when finished.
private struct ToastGlyph: View {
    let kind: Toast.Kind

    var body: some View {
        ZStack {
            switch kind {
            case .queued:
                Circle().stroke(NothingTheme.amber, lineWidth: 1.5).frame(width: 14, height: 14)
                ripple(NothingTheme.amber, period: 1.4)
            case .running:
                Circle().stroke(NothingTheme.amber.opacity(0.25), lineWidth: 1.5).frame(width: 14, height: 14)
                Loop(period: 0.9) { phase in
                    Circle().trim(from: 0, to: 0.3).stroke(NothingTheme.amber, style: StrokeStyle(lineWidth: 1.5, lineCap: .round))
                        .frame(width: 14, height: 14).rotationEffect(.degrees(phase * 360))
                }
            case .passed:
                Circle().fill(NothingTheme.green).frame(width: 14, height: 14)
                Image(systemName: "checkmark").font(.system(size: 8, weight: .black)).foregroundStyle(.black)
            case .failed, .alert:
                Circle().fill(NothingTheme.red).frame(width: 14, height: 14)
                ripple(NothingTheme.red, period: 1.2)
                Image(systemName: kind == .alert ? "exclamationmark" : "xmark").font(.system(size: 8, weight: .black)).foregroundStyle(
                    .white)
            case .info:
                Circle().fill(NothingTheme.ink).frame(width: 14, height: 14)
            }
        }
        .frame(width: 18, height: 18)
    }

    private func ripple(_ color: Color, period: Double) -> some View {
        Loop(period: period) { phase in
            Circle().stroke(color, lineWidth: 1).frame(width: 14, height: 14).scaleEffect(1 + phase * 1.2).opacity(0.8 * (1 - phase))
        }
    }
}
