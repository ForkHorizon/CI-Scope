import Foundation
import XCTest
@testable import CI_Scope

final class V2ClientXCTest: XCTestCase {
    private let session = V2ClientSessionContext(
        machineId: "machine-1",
        bootId: "boot-1",
        agentInstanceId: "agent-1",
        sessionId: "session-1",
        sessionEpoch: 4
    )

    func testEnvelopeHashIsCanonicalAndDetectsTampering() throws {
        struct Payload: Codable, Equatable {
            let z: Int
            let a: String
        }
        let payload = Payload(z: 1, a: "x")
        let request = try V2ClientRequestEnvelope(
            payload: payload,
            session: session,
            fencing: V2ClientFencingContext(localOwnerEpoch: 7, sessionEpoch: 4, fencingToken: "fence-1"),
            requestId: "request-1"
        )
        XCTAssertNoThrow(try request.validatePayloadHash())
        var object = try XCTUnwrap(JSONSerialization.jsonObject(with: JSONEncoder().encode(request)) as? [String: Any])
        object["payload"] = ["a": "tampered", "z": 2]
        let decoded = try JSONDecoder().decode(
            V2ClientRequestEnvelope<Payload>.self,
            from: JSONSerialization.data(withJSONObject: object)
        )
        XCTAssertThrowsError(try decoded.validatePayloadHash())
    }

    func testLeaseMachineDrainsAndExpires() throws {
        let now = Date(timeIntervalSince1970: 100)
        var lease = V2ClientControlLeaseMachine()
        try lease.apply(.acquired(controlToken: "token", expiresAt: now.addingTimeInterval(30)), now: now)
        XCTAssertTrue(lease.state.canClaim(at: now))
        try lease.apply(.drainRequested(controlToken: "token", deadline: now.addingTimeInterval(5)), now: now)
        XCTAssertFalse(lease.state.canClaim(at: now))
        lease.expireIfNeeded(at: now.addingTimeInterval(5))
        XCTAssertEqual(lease.state, .expired)
    }

    func testStatusProjectionNeverReportsReadyWhileDraining() {
        let projection = V2ClientStatusProjection(
            health: V2ClientStatusHealth(
                processAlive: true,
                schedulerHealthy: true,
                controlLeaseActive: true,
                serverConnected: true
            ),
            safety: V2ClientStatusSafety(
                draining: true,
                recoveryBlocked: false,
                projectionLagging: false
            )
        )
        XCTAssertFalse(projection.readyToClaim)
    }

    func testAuthorityStateDefaultsToLegacyBroker() {
        let suiteName = "V2ClientXCTest.defaults"
        let defaults = UserDefaults(suiteName: suiteName)!
        defaults.removePersistentDomain(forName: suiteName)
        defaults.set(false, forKey: V2ClientFeature.statusAdapterKey)
        XCTAssertEqual(V2ClientFeature.authorityState(defaults: defaults), .legacyBroker)
        XCTAssertFalse(V2ClientFeature.statusAdapterEnabled(defaults: defaults))
    }

    func testUnifiedManifestRejectsUnknownVersionAndDuplicateIDs() throws {
        XCTAssertThrowsError(
            try CIScopeManifest.decode(Data(#"{"version":2,"checks":[{"id":"lint","type":"code-linter"}]}"#.utf8))
        ) { error in
            XCTAssertEqual(
                error.localizedDescription, UnifiedChecksError.unsupportedManifestVersion.localizedDescription)
        }
        XCTAssertThrowsError(
            try CIScopeManifest.decode(
                Data(#"{"version":1,"checks":[{"id":"lint","type":"code-linter"},{"id":"lint","type":"python-quality"}]}"#.utf8)
            )
        ) { error in
            XCTAssertEqual(error.localizedDescription, UnifiedChecksError.duplicateCheckID.localizedDescription)
        }
    }

    func testUnifiedChecksSeedRendersLocalManifestWithoutWorkflow() throws {
        XCTAssertTrue(AutomationScriptSeedProvider.defaultSeedIDs.contains("ci-scope-unified-checks"))
        let script = AutomationScriptSeedProvider.fallbackUnifiedChecksSeed()
        let project = CIProject(
            id: "forkhorizon/soma", title: "Soma", repositoryOwner: "ForkHorizon",
            repositoryName: "Soma", repositorySlug: "ForkHorizon/Soma",
            remoteURL: "https://github.com/ForkHorizon/Soma.git")
        let renderer = AutomationScriptRenderer(
            script: script,
            project: project,
            variableValues: [:],
            defaultBranch: "main")

        try renderer.validate()
        let files = try renderer.renderedFiles()
        XCTAssertEqual(Set(files.map(\.destinationPath)), [".ci-scope.json"])
        XCTAssertFalse(files.contains { $0.destinationPath.hasPrefix(".github/workflows/") })
        XCTAssertNoThrow(
            try JSONSerialization.jsonObject(
                with: Data(try XCTUnwrap(files.first { $0.id == "manifest" }?.contents).utf8)))
    }

    func testUnifiedChecksSeedDoesNotRequireRunnerLabelsOrGateSHA() {
        let script = AutomationScriptSeedProvider.fallbackUnifiedChecksSeed()
        let project = CIProject(
            id: "forkhorizon/soma", title: "Soma", repositoryOwner: "ForkHorizon",
            repositoryName: "Soma", repositorySlug: "ForkHorizon/Soma",
            remoteURL: "https://github.com/ForkHorizon/Soma.git")
        let renderer = AutomationScriptRenderer(
            script: script,
            project: project,
            variableValues: [:],
            defaultBranch: "main")

        XCTAssertNoThrow(try renderer.validate())
    }
}

final class GateCoverageXCTest: XCTestCase {
    func testSettingsUsesV2PullRequestWebhook() {
        let settings = CIQueueSettingsSnapshot(
            serverModeEnabled: true,
            serverURL: "https://ci.forkhorizon.com/",
            localToken: "",
            webhookSecret: "",
            deepSeekAPIKey: "",
            machineID: "mac-1",
            machineName: "Mac",
            labelsText: "local-gates",
            capacity: 1
        )
        XCTAssertEqual(settings.webhookURL, "https://ci.forkhorizon.com/api/ci/v2/webhooks/github")
    }

    @MainActor
    func testLocalManifestAndUnknownStates() throws {
        var script = AutomationScript.empty(uniqueID: "code-linter")
        script.defaultSeedID = "code-linter"
        let manifest = try CIScopeManifest.decode(Data(#"{"version":1,"checks":[{"id":"code-linter","type":"code-linter"}]}"#.utf8))
        var snapshot = ProjectCISnapshot()
        snapshot.gateManifest = manifest
        XCTAssertEqual(script.matchingGate(in: snapshot)?.id, "code-linter")
        XCTAssertNil(script.matchingGate(in: ProjectCISnapshot()))
        XCTAssertEqual(GateMatrixViewModel.presence(script, manifest: manifest, lookupFailed: false), .installed)
        XCTAssertEqual(GateMatrixViewModel.presence(script, manifest: nil, lookupFailed: false), .missing)
        XCTAssertEqual(GateMatrixViewModel.presence(script, manifest: nil, lookupFailed: true), .unknown)
    }

    func testStandaloneSeedsPassEffectiveRoutingInputs() throws {
        for id in AutomationScriptSeedProvider.defaultSeedIDs {
            let seed = try AutomationScriptSeedProvider.loadSeed(id)
            let manifest = try XCTUnwrap(seed.files.first { $0.destinationPath == ".ci-scope.json" })
            let parsed = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(manifest.contents.utf8)) as? [String: Any])
            XCTAssertNotNil(parsed["checks"], id)
            XCTAssertFalse(seed.files.contains { $0.destinationPath.hasPrefix(".github/workflows/") }, id)
            XCTAssertTrue(seed.runnerLabels.isEmpty, id)
            XCTAssertEqual(AutomationScriptInstallMode.localRunner.runnerLabels(for: seed), seed.runnerLabels)
        }
    }

    func testUnavailableLocalAdaptersAreNotOffered() {
        XCTAssertThrowsError(try AutomationScriptSeedProvider.loadSeed("web-quality-gate"))
        XCTAssertThrowsError(try AutomationScriptSeedProvider.loadSeed("unity-quality-gate"))
    }

    func testInstallerPreservesExistingPolicyAndMergesManifestChecks() throws {
        let root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: root) }

        let manifestURL = root.appendingPathComponent(".ci-scope.json")
        let policyURL = root.appendingPathComponent(".code-linter.json")
        try Data(#"{"version":1,"checks":[{"id":"existing","type":"code-linter"}]}"#.utf8).write(to: manifestURL)
        try Data(#"{"max_file_lines":123}"#.utf8).write(to: policyURL)

        let files = [
            AutomationScriptFile(
                id: "manifest", destinationPath: ".ci-scope.json", isExecutable: false,
                contents: #"{"version":1,"checks":[{"id":"new","type":"python-tests"}]}"#),
            AutomationScriptFile(
                id: "policy", destinationPath: ".code-linter.json", isExecutable: false,
                contents: #"{"max_file_lines":600}"#),
        ]
        let written = try AutomationScriptInstaller(config: DashboardConfig()).write(files, to: root)

        let manifest = try CIScopeManifest.decode(Data(contentsOf: manifestURL))
        XCTAssertEqual(manifest.checks.map(\.id), ["existing", "new"])
        XCTAssertEqual(String(decoding: try Data(contentsOf: policyURL), as: UTF8.self), #"{"max_file_lines":123}"#)
        XCTAssertEqual(written.map(\.destinationPath), [".ci-scope.json"])
    }
}

final class GitHubCheckRunsXCTest: XCTestCase {
    func testCheckRunsProjectIntoExistingRunRows() throws {
        let pullRequest = try JSONDecoder().decode(
            GitHubPullRequestHead.self,
            from: Data(#"{"number":17,"title":"Add local gates","html_url":"https://github.com/acme/repo/pull/17","head":{"sha":"0123456789012345678901234567890123456789","ref":"feature/local-gates"}}"#.utf8)
        )
        let response = try JSONDecoder().decode(
            GitHubCheckRunsResponse.self,
            from: Data(#"{"total_count":2,"check_runs":[{"id":51,"name":"Code Linter","status":"completed","conclusion":"success","head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","started_at":"2026-10-30T10:00:00Z","completed_at":"2026-10-30T10:00:04Z","created_at":"2026-10-30T10:00:00Z","html_url":"https://github.com/acme/repo/runs/51"},{"id":52,"name":"Python Tests","status":"in_progress","conclusion":null,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","started_at":null,"completed_at":null,"created_at":"2026-10-30T10:00:01Z","html_url":null}]}"#.utf8)
        )

        let runs = response.checkRuns.map { $0.projectRun(pullRequest: pullRequest, repositorySlug: "acme/repo") }
        XCTAssertEqual(runs.map(\.databaseId), [51, 52])
        XCTAssertEqual(runs[0].displayTitle, "Add local gates")
        XCTAssertEqual(runs[0].workflowName, "Code Linter")
        XCTAssertEqual(runs[0].event, "pull_request")
        XCTAssertEqual(runs[0].headBranch, "feature/local-gates")
        XCTAssertEqual(runs[0].headSha, String(repeating: "a", count: 40))
        XCTAssertEqual(runs[0].url, "https://github.com/acme/repo/runs/51")
        XCTAssertEqual(runs[0].updatedAt, "2026-10-30T10:00:04Z")
        XCTAssertEqual(runs[1].status, "in_progress")
        XCTAssertEqual(runs[1].url, pullRequest.htmlURL)
    }
}
