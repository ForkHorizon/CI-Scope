// Jobs the Mac gave back: why they wait, what their row tells afterwards, and the toast.
import XCTest
@testable import CI_Scope

@MainActor
final class GateJobPauseXCTest: XCTestCase {
    private func jobJSON(_ status: String, _ extra: String = "") -> String {
        """
        {"id":"j","repository":"o/r","pullRequest":1,"headSha":"abcdef0123","status":"\(status)",\
        "attempts":1,"createdAt":1000,"updatedAt":2000\(extra)}
        """
    }

    private func job(_ status: String, _ extra: String = "") throws -> GateJob {
        try JSONDecoder().decode(GateJob.self, from: Data(jobJSON(status, extra).utf8))
    }

    private func reply(_ extra: String) throws -> GateJobsReply {
        try JSONDecoder().decode(GateJobsReply.self, from: Data(#"{"recent":[\#(jobJSON("queued"))]\#(extra)}"#.utf8))
    }

    func testReplyWithAndWithoutAgentPause() throws {
        XCTAssertEqual(try reply(#","agentPause":{"reason":"heat","since":5}"#).agentPause?.reason, "heat")
        for extra in ["", #","agentPause":null"#, #","agentPause":"heat""#, #","agentPause":{"since":5}"#] {
            let old = try reply(extra)
            XCTAssertNil(old.agentPause, extra)
            XCTAssertEqual(old.recent.count, 1, extra)
        }
    }

    func testAnOldServersJobHasNoPauseFields() throws {
        let old = try job("succeeded", #","report":{"status":"passed","summary":"ok"}"#)
        XCTAssertNil(old.waitingFor)
        XCTAssertNil(old.returns)
        XCTAssertNil(old.lastReturn)
        XCTAssertNil(old.report?.thermal)
        XCTAssertNil(old.machineHistory)
    }

    func testWaitingReasonPrefersTheJobThenTheMacThenTheQueue() throws {
        let pause = GateJobsReply.AgentPause(reason: "battery")
        let givenBack = try job("queued", #","waitingFor":"lid-closed""#)
        let plain = try job("queued")
        XCTAssertEqual(givenBack.waitingReason(agentPause: pause, running: 1), "Paused by the Mac: the lid is closed")
        XCTAssertEqual(plain.waitingReason(agentPause: pause, running: 1), "Waiting for the Mac: the battery is below its threshold")
        XCTAssertEqual(plain.waitingReason(agentPause: nil, running: 0), "Waiting for the agent to pick it up")
        XCTAssertEqual(plain.waitingReason(agentPause: nil, running: 1), "Behind 1 running check on the agent")
        XCTAssertEqual(plain.waitingReason(agentPause: nil, running: 2), "Behind 2 running checks on the agent")
    }

    func testPauseTexts() {
        XCTAssertEqual(GateJob.pauseText("heat"), "the Mac is too hot")
        XCTAssertEqual(GateJob.pauseText("sleep"), "the Mac went to sleep")
        XCTAssertEqual(GateJob.pauseText("moonlight"), "moonlight")
    }

    func testHistoryTexts() throws {
        func finished(_ thermal: String) -> String { #","report":{"status":"passed","summary":"","thermal":\#(thermal)}"# }
        let back = #","returns":2,"lastReturn":{"reason":"lid-closed","at":5}"#
        let cases: [(String, String, String?)] = [
            ("queued", back, "paused by the Mac 2× (last: lid closed)"),
            ("queued", #","returns":0"#, nil),
            ("queued", #","returns":1"#, "paused by the Mac 1×"),
            ("succeeded", finished(#"{"maxC":88,"maxLevel":"fair"}"#), "max 88 °C"),
            ("failed", finished(#"{"maxC":97,"maxLevel":"serious"}"#), "max 97 °C · thermal level serious"),
            ("succeeded", finished(#"{"maxLevel":"critical"}"#), "thermal level critical"),
            ("succeeded", finished(#"{"maxLevel":"nominal"}"#), nil),
            ("succeeded", back + finished(#"{"maxC":88,"maxLevel":"nominal"}"#), "paused by the Mac 2× (last: lid closed) · max 88 °C"),
            ("running", finished(#"{"maxC":88,"maxLevel":"nominal"}"#), nil),
        ]
        for (status, extra, text) in cases { XCTAssertEqual(try job(status, extra).machineHistory, text, status + extra) }
    }

    func testToastNamesWhyTheMacGaveTheJobBack() throws {
        let givenBack = try job("queued", #","waitingFor":"heat""#)
        XCTAssertEqual(GateJobsMonitor.card(givenBack, previous: "running")?.detail, "Paused by the Mac: the Mac is too hot · abcdef0")
        XCTAssertEqual(GateJobsMonitor.card(givenBack, previous: nil)?.detail, "New pull request check · abcdef0")
        XCTAssertEqual(GateJobsMonitor.card(try job("queued"), previous: "running")?.detail, "Waiting for the agent · abcdef0")
        XCTAssertNil(GateJobsMonitor.card(try job("cancelled"), previous: "running"))
    }

    func testMonitorPublishesThePauseAndClearsIt() async throws {
        let configuration = URLSessionConfiguration.ephemeral
        configuration.protocolClasses = [StubJobsServer.self]
        let monitor = GateJobsMonitor()
        monitor.client.session = URLSession(configuration: configuration)
        monitor.readToken = { "test" }
        monitor.notify = { _, _ in }

        StubJobsServer.body = #"{"recent":[\#(jobJSON("queued"))],"agentPause":{"reason":"sleep","since":5}}"#
        await monitor.refresh()
        XCTAssertNil(monitor.message)
        XCTAssertEqual(monitor.agentPause?.reason, "sleep")
        XCTAssertEqual(monitor.jobs.count, 1)

        StubJobsServer.body = #"{"recent":[],"agentPause":null}"#
        await monitor.refresh()
        XCTAssertNil(monitor.agentPause)
    }
}

/// Answers every request of its session with `body`; nothing reaches the network.
private final class StubJobsServer: URLProtocol {
    nonisolated(unsafe) static var body = ""

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        let response = HTTPURLResponse(
            url: request.url!, statusCode: 200, httpVersion: nil, headerFields: ["content-type": "application/json"])!
        client?.urlProtocol(self, didReceive: response, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(Self.body.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}
