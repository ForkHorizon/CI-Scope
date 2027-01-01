// The temperatures of the last ten minutes, as the app read them, and the line that shows them.
import SwiftUI

/// Kept in memory only: it starts empty with the app and grows while the Activity tab is open.
struct TemperatureHistory: Equatable {
    struct Sample: Equatable {
        /// Seconds since 1970.
        var at: Double
        var celsius: Double
    }

    enum Trend: Equatable { case up, down }

    static let span: Double = 600
    /// Over this many seconds a change of more than `trendDegrees` shows an arrow.
    static let trendSpan: Double = 60
    static let trendDegrees: Double = 2
    /// Samples further apart than this are not joined: nobody was reading in between.
    static let gap: Double = 30

    private(set) var samples: [Sample] = []

    /// Takes a new sample; the same one read again is no news. A clock set back starts the history again.
    mutating func add(_ celsius: Double, at: Double) {
        if let last = samples.last {
            if at == last.at { return }
            if at < last.at { samples = [] }
        }
        samples.append(Sample(at: at, celsius: celsius))
        samples.removeAll { $0.at < at - Self.span }
    }

    /// Nil unless the temperature moved by more than 2 °C in the last minute.
    var trend: Trend? {
        guard let last = samples.last, let first = samples.first(where: { $0.at >= last.at - Self.trendSpan }) else { return nil }
        let change = last.celsius - first.celsius
        return change > Self.trendDegrees ? .up : change < -Self.trendDegrees ? .down : nil
    }

    /// The samples as lines without a gap; empty until there are two to join.
    var lines: [[Sample]] {
        var lines: [[Sample]] = []
        for sample in samples {
            if let last = lines.last?.last, sample.at - last.at <= Self.gap {
                lines[lines.count - 1].append(sample)
            } else {
                lines.append([sample])
            }
        }
        return lines.filter { $0.count > 1 }
    }
}

/// The last ten minutes from left to right, scaled to what they hold, with a dashed line at the hold limit when that is
/// near. Equatable, so it is drawn again only for a new sample or color.
struct TemperatureSparkline: View, Equatable {
    let history: TemperatureHistory
    let holdC: Double?
    /// Of the last point: that of the number beside it.
    let tone: MachineTone

    private static let padding = 2.0
    private static let leastHeight = 15.0
    /// The limit is in the picture when a sample came this near to it.
    private static let holdReach = 10.0
    private static let dot: CGFloat = 5

    /// The temperatures from the bottom to the top of the picture.
    static func range(of samples: [TemperatureHistory.Sample], holdC: Double?) -> ClosedRange<Double> {
        guard var low = samples.map(\.celsius).min(), var high = samples.map(\.celsius).max() else { return 40...110 }
        if let holdC, holdC >= low - holdReach, holdC <= high + holdReach { (low, high) = (min(low, holdC), max(high, holdC)) }
        let missing = max(0, leastHeight - (high - low + 2 * padding)) / 2
        return (low - padding - missing)...(high + padding + missing)
    }

    static func height(of celsius: Double, in height: CGFloat, range: ClosedRange<Double>) -> CGFloat {
        let share = (min(max(celsius, range.lowerBound), range.upperBound) - range.lowerBound) / (range.upperBound - range.lowerBound)
        return height * (1 - share)
    }

    var body: some View {
        let lines = history.lines
        if let last = lines.last?.last {
            let range = Self.range(of: lines.flatMap { $0 }, holdC: holdC)
            GeometryReader { area in
                let size = area.size
                let point = { (sample: TemperatureHistory.Sample) in
                    CGPoint(
                        x: size.width * (1 - (last.at - sample.at) / TemperatureHistory.span),
                        y: Self.height(of: sample.celsius, in: size.height, range: range))
                }
                if let holdC, range.contains(holdC) {
                    Path { path in
                        let y = Self.height(of: holdC, in: size.height, range: range)
                        path.move(to: CGPoint(x: 0, y: y))
                        path.addLine(to: CGPoint(x: size.width, y: y))
                    }
                    .stroke(NothingTheme.amber, style: StrokeStyle(lineWidth: 1, dash: [3, 3]))
                }
                Path { path in
                    for line in lines { path.addLines(line.map(point)) }
                }
                .stroke(NothingTheme.inkDim, style: StrokeStyle(lineWidth: 1, lineJoin: .round))
                Circle().fill(tone.color).frame(width: Self.dot, height: Self.dot).position(point(last))
            }
            .accessibilityHidden(true)
        }
    }
}
