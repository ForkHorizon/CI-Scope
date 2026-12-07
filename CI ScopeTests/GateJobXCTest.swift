// A running job is timed from when the agent took it, not from when it was queued.
import XCTest
@testable import CI_Scope

final class GateJobXCTest: XCTestCase {
    private func job(_ status: String, leasedAt: Int?) throws -> GateJob {
        let lease = leasedAt.map { ",\"leasedAt\":\($0)" } ?? ""
        let json = """
            {"id":"j","repository":"o/r","pullRequest":1,"headSha":"abc","status":"\(status)",\
            "attempts":1,"createdAt":1000,"updatedAt":2000\(lease)}
            """
        return try JSONDecoder().decode(GateJob.self, from: Data(json.utf8))
    }

    func testTimerStartsWhenTheAgentTookTheJob() throws {
        XCTAssertEqual(try job("running", leasedAt: 1500).timerStart, 1500)
        XCTAssertEqual(try job("queued", leasedAt: 1500).timerStart, 1000, "a requeued job counts its wait again")
        XCTAssertEqual(try job("leased", leasedAt: nil).timerStart, 1000, "an older server sends no leasedAt")
    }
}
