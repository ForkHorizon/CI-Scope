import Foundation

// Emergency fallbacks used when the bundled JSON seeds are missing.
extension AutomationScriptSeedProvider {
    static func fallbackCodeLinterSeed() -> AutomationScript {
        AutomationScript(
            id: "code-linter",
            title: "Code Linter",
            summary:
                "Checks file & function length, nesting depth, parameter counts, comment blocks, and type counts.",
            detail: "Registers Code Linter in the local CI Scope queue; the Mac runs the shared gate executor.",
            runnerLabels: [],
            branchName: "ci-scope/install-{{script_id}}",
            commitMessage: "Add {{script_title}}",
            pullRequestTitle: "Add {{script_title}}",
            pullRequestBody: "Adds `.code-linter.json` and registers Code Linter in `.ci-scope.json` for local execution.",
            variables: [],
            files: fallbackFiles,
            defaultSeedID: "code-linter"
        )
    }

    static func fallbackSwiftQualityGateSeed() -> AutomationScript {
        AutomationScript(
            id: "swift-quality-gate",
            title: "Swift Quality Gate",
            summary: "Builds Swift projects and blocks formatting and dead-code regressions.",
            detail:
                "Registers the Swift quality gate for local Mac execution, plus JSON and swift-format configs.",
            runnerLabels: [],
            branchName: "ci-scope/install-{{script_id}}",
            commitMessage: "Add {{script_title}}",
            pullRequestTitle: "Add {{script_title}}",
            pullRequestBody: fallbackSwiftQualityPullRequestBody,
            variables: [],
            files: fallbackSwiftQualityFiles,
            defaultSeedID: "swift-quality-gate"
        )
    }

    static func fallbackSwiftCompileGateSeed() -> AutomationScript {
        AutomationScript(
            id: "swift-compile-gate",
            title: "Swift Compile Gate",
            summary: "Compiles Swift projects and blocks configured critical warnings.",
            detail:
                "Registers the Swift compile gate for local Mac execution.",
            runnerLabels: [],
            branchName: "ci-scope/install-{{script_id}}",
            commitMessage: "Add {{script_title}}",
            pullRequestTitle: "Add {{script_title}}",
            pullRequestBody: fallbackSwiftCompileGatePullRequestBody,
            variables: [],
            files: fallbackSwiftCompileGateFiles,
            defaultSeedID: "swift-compile-gate"
        )
    }

    static var fallbackFiles: [AutomationScriptFile] {
        [
            AutomationScriptFile(
                id: "config",
                destinationPath: ".code-linter.json",
                isExecutable: false,
                contents: """
                    {
                      "max_file_lines": 600,
                      "max_function_lines": 80,
                      "max_nesting_depth": 4,
                      "max_parameters": 5,
                      "max_comment_lines": 5,
                      "max_doc_comment_lines": 50,
                      "max_types_per_file": 5
                    }

                    """
            ),
            AutomationScriptFile(
                id: "manifest",
                destinationPath: ".ci-scope.json",
                isExecutable: false,
                contents: """
                    {
                      "version": 1,
                      "checks": [{
                        "id": "code-linter",
                        "type": "code-linter",
                        "config": ".code-linter.json",
                        "params": {"mode": "auto"},
                        "events": ["pull_request"]
                      }]
                    }

                    """
            ),
        ]
    }

    static var fallbackSwiftQualityFiles: [AutomationScriptFile] {
        [
            AutomationScriptFile(
                id: "config",
                destinationPath: ".{{script_slug}}.json",
                isExecutable: false,
                contents: """
                    {
                      "xcode_workspace": "",
                      "xcode_project": "",
                      "xcode_scheme": "",
                      "xcode_destination": "generic/platform=macOS",
                      "xcode_configuration": "Debug",
                      "swift_format_config": ".swift-format",
                      "fallback_swift_format_config": ".ci-scope-swift-format.json",
                      "dead_code_enabled": true,
                      "dead_code_install_periphery": true,
                      "periphery_arguments": ["--retain-codable-properties"]
                    }

                    """
            ),
            AutomationScriptFile(
                id: "swift-format-config",
                destinationPath: ".ci-scope-swift-format.json",
                isExecutable: false,
                contents: """
                    {
                      "indentation": {
                        "spaces": 4
                      },
                      "lineLength": 140,
                      "version": 1
                    }

                    """
            ),
            localManifestFile(id: "swift-quality-gate", type: "swift-quality", config: ".{{script_slug}}.json", resources: ["xcode"]),
        ]
    }

    static var fallbackSwiftCompileGateFiles: [AutomationScriptFile] {
        [
            localManifestFile(id: "swift-compile-gate", type: "swift-compile", config: ".{{script_slug}}.json", resources: ["xcode"])
        ]
    }

    static func localManifestFile(
        id: String, type: String, config: String? = nil, resources: [String] = []
    ) -> AutomationScriptFile {
        var check: [String: Any] = ["id": id, "type": type, "events": ["pull_request"]]
        if let config { check["config"] = config }
        if !resources.isEmpty { check["resources"] = resources }
        let data = (try? JSONSerialization.data(
            withJSONObject: ["version": 1, "checks": [check]], options: [.prettyPrinted, .sortedKeys])) ?? Data("{}".utf8)
        return AutomationScriptFile(
            id: "manifest", destinationPath: ".ci-scope.json", isExecutable: false,
            contents: String(decoding: data, as: UTF8.self) + "\n")
    }

    /// Shared shape for gates supported by the local executor.
    static func fallbackSimpleGateSeed(
        _ blurb: GateBlurb,
        gate: String,
        withConfig: Bool = false
    ) -> AutomationScript {
        let id = blurb.id
        return AutomationScript(
            id: id,
            title: blurb.title,
            summary: blurb.summary,
            detail: blurb.detail,
            runnerLabels: [],
            branchName: "ci-scope/install-{{script_id}}",
            commitMessage: "Add {{script_title}}",
            pullRequestTitle: "Add {{script_title}}",
            pullRequestBody: fallbackPullRequestBody,
            variables: [],
            files: [localManifestFile(id: id, type: localType(for: gate), config: withConfig ? ".{{script_slug}}.json" : nil)],
            defaultSeedID: id
        )
    }

    private static func localType(for gate: String) -> String {
        switch gate {
        case "python-quality.yml": "python-quality"
        case "go-quality.yml": "go-quality"
        case "slop-review.yml": "slop-review"
        case "swift-quality.yml": "swift-quality"
        case "swift-compile.yml": "swift-compile"
        default: "unsupported"
        }
    }

    static func fallbackWebQualityGateSeed() -> AutomationScript {
        fallbackSimpleGateSeed(
            GateBlurb(
                id: "web-quality-gate",
                title: "Web Quality Gate",
                summary: "Typechecks TS/JS and blocks dead code, unused dependencies, and copy-paste.",
                detail:
                    "Registers the web gate in .ci-scope.json. No supported local web adapter is available yet."
            ),
            gate: "web-quality.yml"
        )
    }

    static func fallbackUnityQualityGateSeed() -> AutomationScript {
        fallbackSimpleGateSeed(
            GateBlurb(
                id: "unity-quality-gate",
                title: "Unity Quality Gate",
                summary:
                    "Compiles Unity C# with analyzers and blocks warnings and copy-paste in first-party code.",
                detail:
                    "Registers the Unity gate in .ci-scope.json. No supported local Unity adapter is available yet."
            ),
            gate: "unity-quality.yml",
            withConfig: true
        )
    }

    static func fallbackPythonQualityGateSeed() -> AutomationScript {
        fallbackSimpleGateSeed(
            GateBlurb(
                id: "python-quality-gate",
                title: "Python Quality Gate",
                summary: "Runs ruff lint and format checks with a strict anti-slop fallback config.",
                detail:
                    "Registers the local Python quality gate in .ci-scope.json."
            ),
            gate: "python-quality.yml"
        )
    }

    static func fallbackGoQualityGateSeed() -> AutomationScript {
        fallbackSimpleGateSeed(
            GateBlurb(
                id: "go-quality-gate",
                title: "Go Quality Gate",
                summary: "Runs go vet, gofmt, and golangci-lint.",
                detail:
                    "Registers the local Go quality gate in .ci-scope.json."
            ),
            gate: "go-quality.yml"
        )
    }

    static func fallbackSlopReviewSeed() -> AutomationScript {
        fallbackSimpleGateSeed(
            GateBlurb(
                id: "slop-review",
                title: "Slop Review",
                summary: "Advisory DeepSeek LLM review of PR diffs for AI-slop; never blocks the merge.",
                detail:
                    "Registers the advisory local slop review in .ci-scope.json."
            ),
            gate: "slop-review.yml"
        )
    }

    static var fallbackPullRequestBody: String {
        """
        Adds {{script_title}} managed by CI Scope.
        """
    }

    static var fallbackSwiftQualityPullRequestBody: String {
        """
        Adds {{script_title}} managed by CI Scope.

        This PR registers local Swift build, format, and dead-code gates.
        """
    }

    static var fallbackSwiftCompileGatePullRequestBody: String {
        """
        Adds {{script_title}} managed by CI Scope.

        This PR registers the local Swift compile gate and configured warning policy.
        """
    }
}
