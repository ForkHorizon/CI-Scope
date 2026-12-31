// The words and colors of the "This Mac" tile for every state the agent can write.
import XCTest
@testable import CI_Scope

final class MachineStatusXCTest: XCTestCase {
    private func state(_ mode: String, _ reason: String = "", detail: String = "why", celsius: Int? = 62) -> MachineState {
        MachineState(
            updatedAt: 0, mode: mode, reason: reason, detail: detail, thermalLevel: "nominal", hottestC: celsius,
            sensors: celsius == nil ? "unavailable" : "ok", keepAwake: false, batteryMinPercent: 30)
    }

    func testEveryModeAndReasonHasItsTextAndColor() {
        let cases: [(String, String, String, MachineTone)] = [
            ("work", "", "Working", .good),
            ("hold", "heat", "Overheated — no new checks · 62 °C", .warning),
            ("hold", "", "Holding new checks", .warning),
            ("paused", "heat", "Overheated — checks stopped · 62 °C", .alarm),
            ("paused", "lid-closed", "Paused — lid closed", .warning),
            ("paused", "battery", "Paused — battery below 30 %", .warning),
            ("paused", "sleep", "Paused — going to sleep", .warning),
            ("paused", "moonlight", "Paused", .warning),
            ("resting", "", "Paused", .warning),
        ]
        for (mode, reason, headline, tone) in cases {
            let status = MachineStatus(state(mode, reason))
            XCTAssertEqual(status.headline, headline, "\(mode)/\(reason)")
            XCTAssertEqual(status.tone, tone, "\(mode)/\(reason)")
            XCTAssertEqual(status.detail, "why", "\(mode)/\(reason)")
            XCTAssertEqual(status.temperature, "62 °C", "\(mode)/\(reason)")
        }
    }

    func testThrottledChecksAreNamedAndRed() {
        let detail = "heat: throttled, PMU tdie4 106 °C, the limit is 105 °C; work resumes after 1m0s below 90 °C"
        let status = MachineStatus(state("hold", "heat", detail: detail, celsius: 106))
        XCTAssertEqual(status.headline, "Overheated — checks slowed down · 106 °C")
        XCTAssertEqual(status.tone, .alarm)
        XCTAssertEqual(status.temperatureTone, .alarm)
        XCTAssertEqual(status.detail, detail)
    }

    func testHoldFromTheTemperatureAloneIsNotThrottled() {
        let status = MachineStatus(state("hold", "heat", detail: "heat: PMU tdie4 93 °C, the limit is 90 °C", celsius: 93))
        XCTAssertEqual(status.headline, "Overheated — no new checks · 93 °C")
        XCTAssertEqual(status.temperatureTone, .warning)
    }

    func testUnavailableSensorsShowNoTemperature() {
        let hot = MachineStatus(state("hold", "heat", celsius: nil))
        XCTAssertNil(hot.temperature)
        XCTAssertEqual(hot.headline, "Overheated — no new checks")
        var leftover = state("work")
        leftover.sensors = "unavailable"
        XCTAssertNil(MachineStatus(leftover).temperature)
    }

    func testThermalLevels() {
        let cases: [(String?, String, MachineTone)] = [
            ("nominal", "nominal", .quiet), ("fair", "fair", .quiet), ("serious", "serious", .warning),
            ("critical", "critical", .alarm), ("unknown", "unknown", .quiet), ("tepid", "unknown", .quiet), (nil, "unknown", .quiet),
        ]
        for (level, text, tone) in cases {
            var input = state("work")
            input.thermalLevel = level
            XCTAssertEqual(MachineStatus(input).thermalLevel, text)
            XCTAssertEqual(MachineStatus(input).thermalTone, tone, text)
        }
    }

    func testAStoppedAgentShowsNothingOfItsLastState() {
        let status = MachineStatus(nil)
        XCTAssertEqual(status.headline, "Agent not running")
        XCTAssertEqual(status.tone, .quiet)
        XCTAssertNil(status.temperature)
        XCTAssertNil(status.thermalLevel)
        XCTAssertFalse(status.keepsAwake)
    }

    func testKeepAwakeAndAnUnknownBatteryMinimum() {
        var input = state("paused", "battery")
        XCTAssertFalse(MachineStatus(input).keepsAwake)
        input.keepAwake = true
        input.batteryMinPercent = nil
        XCTAssertTrue(MachineStatus(input).keepsAwake)
        XCTAssertEqual(MachineStatus(input).headline, "Paused — battery low")
    }

    func testTonesUseTheThemeColors() {
        XCTAssertEqual(MachineTone.good.color, NothingTheme.green)
        XCTAssertEqual(MachineTone.warning.color, NothingTheme.amber)
        XCTAssertEqual(MachineTone.alarm.color, NothingTheme.red)
        XCTAssertEqual(MachineTone.plain.color, NothingTheme.ink)
        XCTAssertEqual(MachineTone.quiet.color, NothingTheme.inkDim)
    }
}
