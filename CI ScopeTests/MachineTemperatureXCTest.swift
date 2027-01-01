// The smoothed temperature in the agent's state file and on the tile: the number, its colour, the limit, and its age.
import XCTest
@testable import CI_Scope

final class MachineTemperatureXCTest: XCTestCase {
    private static let now = 1_798_700_000_000.0

    /// What the agent writes now (agent/machine/statefile.go).
    private func file(_ celsius: Double, sampledAt: Double = now, updatedAt: Double = now, hold: Int = 95, stop: Int = 105) -> String {
        """
        {"version":1,"updatedAt":\(Int(updatedAt)),"since":1,"mode":"work","reason":"","detail":"the lid is open","lid":"open","power":"ac",
        "batteryPercent":80,"externalDisplay":false,"thermalLevel":"nominal","hottestC":\(Int(celsius.rounded())),"sensors":"ok",
        "keepAwake":false,"batteryMinPercent":30,"smoothedC":\(celsius),"rawHottestC":99.9,"sampledAt":\(Int(sampledAt)),
        "heatHoldC":\(hold),"heatStopC":\(stop),"heatSince":1,"heatStartedC":96.2}
        """
    }

    private func load(_ json: String) throws -> MachineState? {
        let url = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: url) }
        try Data(json.utf8).write(to: url)
        return MachineState.load(from: url, now: Date(timeIntervalSince1970: Self.now / 1000))
    }

    private func status(_ json: String) throws -> MachineStatus { MachineStatus(try XCTUnwrap(load(json))) }

    func testTheNumberIsRoundedToTheNearestDegree() throws {
        for (celsius, text) in [(86.1, "86 °C"), (86.4, "86 °C"), (86.5, "87 °C"), (95.5, "96 °C")] {
            XCTAssertEqual(try status(file(celsius)).temperature, text)
        }
    }

    func testTheNumberNeverShowsALimitThatIsNotReached() throws {
        let cases: [(Double, String, MachineTone)] = [
            (94.4, "94 °C", .warning), (94.5, "94 °C", .warning), (94.9, "94 °C", .warning),
            (94.99, "94 °C", .warning), (95, "95 °C", .warning),
            (104.5, "104 °C", .warning), (104.96, "104 °C", .warning), (105, "105 °C", .alarm), (105.5, "106 °C", .alarm),
        ]
        for (celsius, text, tone) in cases {
            let status = try status(file(celsius))
            XCTAssertEqual(status.temperature, text, "\(celsius)")
            XCTAssertEqual(status.temperatureTone, tone, "\(celsius)")
        }
        var old = try XCTUnwrap(load(file(94.6)))
        (old.heatHoldC, old.heatStopC) = (nil, nil)
        XCTAssertEqual(MachineStatus(old).temperature, "95 °C", "without limits the nearest degree")
    }

    func testTheLimitBesideTheNumberIsTheOneThatMatters() throws {
        let cases: [(String, String, String, String)] = [
            ("work", "", "x", "no new checks from 95 °C"), ("hold", "heat", "heat: x", "no new checks from 95 °C"),
            ("hold", "heat", "heat: throttled, x", "checks slowed from 105 °C"), ("paused", "heat", "heat: x", "checks slowed from 105 °C"),
            ("paused", "battery", "x", "no new checks from 95 °C"),
        ]
        for (mode, reason, detail, limit) in cases {
            var state = try XCTUnwrap(load(file(101)))
            (state.mode, state.reason, state.detail) = (mode, reason, detail)
            XCTAssertEqual(MachineStatus(state).limit, limit, "\(mode)/\(reason)")
        }
    }

    func testTheColourFollowsTheLimitsInTheFile() throws {
        let cases: [(Double, Int, Int, MachineTone)] = [
            (89.9, 95, 105, .plain), (90, 95, 105, .warning), (104.9, 95, 105, .warning), (105, 95, 105, .alarm),
            (64.9, 70, 80, .plain), (65, 70, 80, .warning), (80, 70, 80, .alarm), (95, 109, 110, .plain),
        ]
        for (celsius, hold, stop, tone) in cases {
            let status = try status(file(celsius, hold: hold, stop: stop))
            XCTAssertEqual(status.temperatureTone, tone, "\(celsius) with \(hold)/\(stop)")
            XCTAssertEqual(status.limit, "no new checks from \(hold) °C")
            XCTAssertEqual(status.holdC, Double(hold))
        }
    }

    func testTheAgeIsThatOfTheSensorRead() throws {
        XCTAssertNotNil(try load(file(80, sampledAt: Self.now - 44_000, updatedAt: Self.now - 300_000)))
        XCTAssertNil(try load(file(80, sampledAt: Self.now - 46_000)), "a fresh file with an old temperature")
    }

    func testAnOlderAgentsFileStillShows() throws {
        let old = #"{"updatedAt":\#(Int(Self.now)),"mode":"hold","reason":"heat","detail":"heat: x","hottestC":97,"sensors":"ok"}"#
        let status = try status(old)
        XCTAssertEqual(status.temperature, "97 °C")
        XCTAssertEqual(status.headline, "Overheated — no new checks · 97 °C")
        XCTAssertEqual(status.temperatureTone, .warning)
        XCTAssertNil(status.limit)
        XCTAssertEqual(try load(old)?.measuredAt, Self.now)
    }

    /// The app of before `smoothedC`, as it was: a fraction in `hottestC` would make it say that the agent is not running.
    func testTheAppOfBeforeReadsTheNewFile() throws {
        struct OldState: Decodable {
            var updatedAt: Double
            var mode: String
            var reason: String?
            var detail: String?
            var thermalLevel: String?
            var hottestC: Int?
            var sensors: String?
            var keepAwake: Bool?
            var batteryMinPercent: Int?
        }
        let old = try JSONDecoder().decode(OldState.self, from: Data(file(93.4).utf8))
        XCTAssertEqual(old.hottestC, 93)
        XCTAssertEqual(old.mode, "work")
        XCTAssertThrowsError(try JSONDecoder().decode(OldState.self, from: Data(#"{"updatedAt":1,"mode":"work","hottestC":93.4}"#.utf8)))
    }

    func testTheNumberIsAtLeastAsLoudAsTheStateOfHeat() throws {
        let throttled = "heat: throttled, started at 105 °C"
        let cases: [(String, String, String, Double, MachineTone)] = [
            ("paused", "heat", "heat: x", 80, .alarm), ("paused", "heat", "heat: x", 101, .alarm), ("hold", "heat", throttled, 99, .alarm),
            ("hold", "heat", "heat: x", 80, .warning), ("hold", "heat", "heat: x", 105, .alarm),
            ("paused", "battery", "x", 80, .plain), ("paused", "battery", "x", 91, .warning), ("paused", "lid-closed", "x", 105, .alarm),
        ]
        for (mode, reason, detail, celsius, tone) in cases {
            var state = try XCTUnwrap(load(file(celsius)))
            (state.mode, state.reason, state.detail) = (mode, reason, detail)
            XCTAssertEqual(MachineStatus(state).temperatureTone, tone, "\(mode)/\(reason) at \(celsius)")
        }
    }

    func testThePictureFitsTheSamplesAndANearLimit() {
        func range(_ celsius: [Double], _ hold: Double?) -> ClosedRange<Double> {
            TemperatureSparkline.range(of: celsius.map { .init(at: 0, celsius: $0) }, holdC: hold)
        }
        XCTAssertEqual(range([60, 80], 95), 58...82, "the limit is far away")
        XCTAssertEqual(range([60, 84.9], 95).upperBound, 86.9, accuracy: 0.001)
        XCTAssertEqual(range([60, 85], 95), 58...97)
        XCTAssertEqual(range([105, 120], 95), 93...122)
        XCTAssertEqual(range([80, 100], 95), 78...102)
        XCTAssertEqual(range([70, 72], 95), 63.5...78.5, "at least 15 degrees")
        XCTAssertEqual(range([70, 72], nil), 63.5...78.5)
        XCTAssertEqual(TemperatureSparkline.height(of: 70, in: 28, range: 60...80), 14)
    }

    private func history(_ samples: [(Double, Double)]) -> TemperatureHistory {
        var history = TemperatureHistory()
        for (at, celsius) in samples { history.add(celsius, at: at) }
        return history
    }

    func testTheHistoryKeepsTenMinutes() {
        let history = history((0...900).map { (Double($0) * 2, 80) })
        XCTAssertEqual(history.samples.count, 301)
        XCTAssertEqual(history.samples.first?.at, 1200)
        XCTAssertEqual(history.samples.last?.at, 1800)
    }

    func testTheSameSampleCountsOnceAndAClockSetBackStartsAgain() {
        XCTAssertEqual(history([(10, 80), (10, 80)]).samples.count, 1)
        XCTAssertEqual(history([(10, 80), (12, 80), (5, 70)]).samples.map(\.at), [5])
    }

    func testTheArrowNeedsMoreThanTwoDegreesInAMinute() {
        XCTAssertNil(history([]).trend)
        XCTAssertNil(history([(0, 80)]).trend)
        XCTAssertNil(history([(0, 80), (60, 82)]).trend)
        XCTAssertEqual(history([(0, 80), (60, 82.1)]).trend, .up)
        XCTAssertEqual(history([(0, 80), (60, 77.9)]).trend, .down)
        XCTAssertNil(history([(0, 80), (20, 90), (61, 90)]).trend, "the rise is over a minute old")
    }

    func testTheLineNeedsTwoPointsAndIsBrokenByAGap() {
        XCTAssertTrue(history([(0, 80)]).lines.isEmpty)
        XCTAssertEqual(history([(0, 80), (2, 81)]).lines.map(\.count), [2])
        XCTAssertEqual(history([(0, 80), (2, 81), (40, 82), (42, 83), (44, 84), (90, 1)]).lines.map(\.count), [2, 3])
    }

    func testAPointStaysInsideThePicture() {
        XCTAssertEqual(TemperatureSparkline.height(of: 120, in: 70, range: 40...110), 0)
        XCTAssertEqual(TemperatureSparkline.height(of: 95, in: 70, range: 40...110), 15, accuracy: 0.001)
        XCTAssertEqual(TemperatureSparkline.height(of: 20, in: 70, range: 40...110), 70)
    }
}
