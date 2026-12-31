// The agent's state file: what the app reads from it, and every way it can fail to describe a running agent.
import XCTest
@testable import CI_Scope

final class MachineStateXCTest: XCTestCase {
    private let writtenAt = 1_798_700_000_000
    private var folder: URL!
    private var file: URL { folder.appendingPathComponent("machine-state.json") }

    override func setUpWithError() throws {
        folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws { try FileManager.default.removeItem(at: folder) }

    private func load(_ json: String, secondsLater: Double = 0) throws -> MachineState? {
        try Data(json.utf8).write(to: file)
        return MachineState.load(from: file, now: Date(timeIntervalSince1970: Double(writtenAt) / 1000 + secondsLater))
    }

    private var minimal: String { #"{"updatedAt":\#(writtenAt),"mode":"work"}"# }

    func testReadsTheWholeFileAndIgnoresUnknownKeys() throws {
        let state = try XCTUnwrap(
            load(
                """
                {"version":1,"updatedAt":\(writtenAt),"since":\(writtenAt),"mode":"hold","reason":"heat","detail":"heat: x",
                "lid":"open","power":"ac","batteryPercent":80,"externalDisplay":true,"thermalLevel":"fair","hottestC":93,
                "sensors":"ok","keepAwake":true,"batteryMinPercent":30,"later":{"a":[1]}}
                """))
        XCTAssertEqual(
            state,
            MachineState(
                updatedAt: Double(writtenAt), mode: "hold", reason: "heat", detail: "heat: x", thermalLevel: "fair", hottestC: 93,
                sensors: "ok", keepAwake: true, batteryMinPercent: 30))
    }

    func testNullsAreUnknown() throws {
        let state = try XCTUnwrap(
            load(#"{"updatedAt":\#(writtenAt),"mode":"work","batteryPercent":null,"externalDisplay":null,"hottestC":null}"#))
        XCTAssertNil(state.hottestC)
    }

    func testAFileOlderThan45SecondsIsAStoppedAgent() throws {
        XCTAssertNotNil(try load(minimal, secondsLater: 44))
        XCTAssertNil(try load(minimal, secondsLater: 46))
        XCTAssertNil(try load(minimal, secondsLater: -46), "a time far in the future is a wrong clock, not a fresh state")
        XCTAssertNil(try load(#"{"updatedAt":-9223372036854775808,"mode":"work"}"#))
    }

    func testMissingAndMalformedFilesAreAStoppedAgent() throws {
        XCTAssertNil(MachineState.load(from: file, now: Date()), "missing")
        for json in ["", "{", "[]", #"{"mode":"work"}"#, #"{"updatedAt":\#(writtenAt)}"#, #"{"updatedAt":"now","mode":"work"}"#] {
            XCTAssertNil(try load(json), json)
        }
        XCTAssertEqual(MachineStatus(try load("{")).headline, "Agent not running")
    }
}
