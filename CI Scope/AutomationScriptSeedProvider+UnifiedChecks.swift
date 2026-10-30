import Foundation

extension AutomationScriptSeedProvider {
    static func fallbackUnifiedChecksSeed() -> AutomationScript {
        AutomationScript(
            id: "ci-scope-unified-checks",
            title: "CI Scope Unified Checks (SOMA pilot)",
            summary: "Registers SOMA's configured gates for local Mac execution.",
            detail: "Adds the SOMA pilot checks to the CI Scope manifest; the local Mac Agent runs them.",
            runnerLabels: [],
            branchName: "ci-scope/install/{{script_id}}",
            commitMessage: "Add {{script_title}}",
            pullRequestTitle: "Add {{script_title}}",
            pullRequestBody: "Registers the SOMA pilot gates in `.ci-scope.json` for the local Mac Agent.",
            variables: [],
            files: [
                AutomationScriptFile(
                    id: "manifest",
                    destinationPath: ".ci-scope.json",
                    isExecutable: false,
                    contents: """
                        {
                          "version": 1,
                          "checks": [
                            {"id": "code-linter", "type": "code-linter", "config": ".code-linter.json", "params": {"mode": "auto"}, "events": ["pull_request"]},
                            {"id": "python-quality", "type": "python-quality", "events": ["pull_request"]},
                            {"id": "go-quality", "type": "go-quality", "workdir": "Soma/go_scanner", "events": ["pull_request"]},
                            {"id": "swift-quality", "type": "swift-quality", "config": ".swift-quality-gate.json", "params": {"run_build": false}, "resources": ["xcode"], "events": ["pull_request"]},
                            {"id": "swift-compile", "type": "swift-compile", "config": ".swift-compile-gate.json", "resources": ["xcode"], "events": ["pull_request"]},
                            {"id": "slop-review", "type": "slop-review", "resources": ["ollama"], "events": ["pull_request"]}
                          ]
                        }

                        """
                )
            ],
            defaultSeedID: "ci-scope-unified-checks"
        )
    }
}
