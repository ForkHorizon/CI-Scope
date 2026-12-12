// A remembered total shows as "≈total"; test steps set on the website survive a save from the app.
import XCTest
@testable import CI_Scope

final class TestStepsXCTest: XCTestCase {
    private func gate(_ extra: String) throws -> GateJob.Gate {
        let json = "{\"id\":\"tests\",\"state\":\"running\",\"current\":3,\"total\":40\(extra)}"
        return try JSONDecoder().decode(GateJob.Gate.self, from: Data(json.utf8))
    }

    func testApproximateTotalIsMarked() throws {
        XCTAssertTrue(try gate(",\"approx\":true").live.hasPrefix("[3/≈40]"))
        XCTAssertTrue(try gate(",\"approx\":false").live.hasPrefix("[3/40]"))
        XCTAssertTrue(try gate("").live.hasPrefix("[3/40]"), "an older agent sends no approx")
    }

    func testTestStepsRoundTrip() throws {
        let json = """
            {"enabled":true,"command":"cargo test","steps":[{"name":"rust","runner":"cargo","command":"cargo test"}]}
            """
        let tests = try JSONDecoder().decode(ProjectConfig.Lanes.Tests.self, from: Data(json.utf8))
        XCTAssertEqual(tests.steps?.first?.runner, "cargo")
        let again = try JSONDecoder().decode(
            ProjectConfig.Lanes.Tests.self, from: JSONEncoder().encode(tests))
        XCTAssertEqual(again, tests)
        let legacy = try JSONEncoder().encode(ProjectConfig.Lanes.Tests(enabled: true, command: "x"))
        XCTAssertFalse(String(decoding: legacy, as: UTF8.self).contains("steps"), "no steps key for a legacy config")
    }
}
