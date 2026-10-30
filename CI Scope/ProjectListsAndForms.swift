import SwiftUI

struct ProjectRunList: View {
    let runs: [GitHubRun]

    var body: some View {
        VStack(alignment: .leading, spacing: 7) {
            Text("Recent Gate Checks")
                .font(.callout.weight(.semibold))
                .foregroundStyle(.secondary)

            ForEach(runs.prefix(8)) { run in
                Link(destination: URL(string: run.url)!) {
                    RunRow(run: run)
                }
                .buttonStyle(.plain)
            }
        }
    }
}
