// The "This Mac" tile: temperature, thermal level and what the agent may do now, live while the tab is open.
import SwiftUI

struct MachineTile: View {
    var url = MachineState.fileURL
    /// Nil until the first read, so the tile never claims a state it has not seen.
    @State private var status: MachineStatus?

    var body: some View {
        MachineTileContent(status: status)
            .task {
                while !Task.isCancelled {
                    let url = url
                    // Off the main thread: the disk may be slow while checks run.
                    status = await Task.detached { MachineStatus(MachineState.load(from: url)) }.value
                    try? await Task.sleep(for: .seconds(2))
                }
            }
    }
}

struct MachineTileContent: View {
    let status: MachineStatus?

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("This Mac").nothingCaption()
                Spacer()
                if let level = status?.thermalLevel {
                    Text("Thermal level: \(level)").font(NothingTheme.small).foregroundStyle((status?.thermalTone ?? .quiet).color)
                }
            }
            if let status { lines(status) } else { Text("Reading…").font(NothingTheme.body).foregroundStyle(NothingTheme.inkDim) }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .nothingTile(alarm: status?.tone == .alarm)
        .accessibilityElement(children: .combine)
    }

    @ViewBuilder
    private func lines(_ status: MachineStatus) -> some View {
        if let temperature = status.temperature {
            Text(temperature).nothingDisplay(34).foregroundStyle(status.temperatureTone.color)
        } else if status.thermalLevel != nil {
            Text("temperature unavailable").font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim)
        }
        HStack(spacing: 8) {
            Circle().fill(status.tone.color).frame(width: 8, height: 8)
            Text(status.headline).font(NothingTheme.body.weight(.semibold)).foregroundStyle(status.tone.color)
        }
        if !status.detail.isEmpty {
            Text(status.detail).font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim).textSelection(.enabled)
        }
        if status.keepsAwake {
            Text("Keeping the Mac awake for a check").font(NothingTheme.small).foregroundStyle(NothingTheme.inkDim)
        }
    }
}
