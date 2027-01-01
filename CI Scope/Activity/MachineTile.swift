// The "This Mac" tile: temperature, thermal level and what the agent may do now, live while the tab is open.
import SwiftUI

struct MachineTile: View {
    var url = MachineState.fileURL
    /// Nil until the first read, so the tile never claims a state it has not seen.
    @State private var status: MachineStatus?
    @State private var history = Self.kept

    /// Outlives the tile, which goes away with the tab.
    @MainActor private static var kept = TemperatureHistory()

    var body: some View {
        MachineTileContent(status: status, history: history)
            .task {
                while !Task.isCancelled {
                    let url = url
                    // Off the main thread: the disk may be slow while checks run.
                    let state = await Task.detached { MachineState.load(from: url) }.value
                    show(state)
                    try? await Task.sleep(for: .seconds(2))
                }
            }
    }

    private func show(_ state: MachineState?) {
        let new = MachineStatus(state)
        if status != new { status = new }
        guard let state, let celsius = state.temperatureC else { return }
        Self.kept.add(celsius, at: state.measuredAt / 1000)
        if history != Self.kept { history = Self.kept }
    }
}

struct MachineTileContent: View {
    let status: MachineStatus?
    var history = TemperatureHistory()

    var body: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 8) {
                Text("This Mac").nothingCaption()
                if let status {
                    Circle().fill(status.tone.color).frame(width: 8, height: 8)
                    Text(status.headline).font(NothingTheme.body.weight(.semibold)).foregroundStyle(status.tone.color)
                } else {
                    Text("Reading…").font(NothingTheme.body).foregroundStyle(NothingTheme.inkDim)
                }
                Spacer()
                if let level = status?.thermalLevel {
                    Text("Thermal level: \(level)").font(NothingTheme.small).foregroundStyle((status?.thermalTone ?? .quiet).color)
                }
            }
            if let status { lines(status) }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .nothingTile(alarm: status?.tone == .alarm)
        .accessibilityElement(children: .combine)
    }

    @ViewBuilder
    private func lines(_ status: MachineStatus) -> some View {
        if let temperature = status.temperature {
            HStack(spacing: 10) {
                Text(temperature).nothingDisplay(26).foregroundStyle(status.temperatureTone.color)
                if let trend = history.trend {
                    Image(systemName: trend == .up ? "arrow.up" : "arrow.down").font(NothingTheme.small.weight(.semibold))
                        .foregroundStyle(status.temperatureTone.color)
                        .accessibilityLabel(trend == .up ? "rising" : "falling")
                }
                if let limit = status.limit {
                    Text(limit).font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim)
                }
                Spacer(minLength: 0)
                TemperatureSparkline(history: history, holdC: status.holdC, tone: status.temperatureTone).equatable()
                    .frame(width: 160, height: 28)
            }
        } else if status.thermalLevel != nil {
            Text("temperature unavailable").font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim)
        }
        if !status.detail.isEmpty {
            Text(status.detail).font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim).textSelection(.enabled)
        }
        if status.keepsAwake {
            Text("Keeping the Mac awake for a check").font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim)
        }
    }
}
