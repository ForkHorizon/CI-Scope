import Foundation

struct AutomationScriptInstaller {
    let config: DashboardConfig
    private let fileManager = FileManager.default

    init(config: DashboardConfig) {
        self.config = config
    }

    func install(
        script: AutomationScript,
        project: CIProject,
        variableValues: [String: String],
        mode: AutomationScriptInstallMode
    ) async throws -> AutomationScriptInstallResult {
        try await prepareRunnerForInstall(script: script, project: project, mode: mode)
        let defaultBranch = try await defaultBranch(for: project)
        let renderer = AutomationScriptRenderer(
            script: script,
            project: project,
            variableValues: variableValues,
            defaultBranch: defaultBranch,
            runnerLabelsOverride: runnerLabels(for: mode, script: script, project: project)
        )
        try renderer.validate()

        let tempRoot = try temporaryRoot()
        let repoURL = try tempRoot.safelyAppendingPathComponent("repo", isDirectory: true)
        try fileManager.createDirectory(at: tempRoot, withIntermediateDirectories: true)
        defer { try? fileManager.removeItem(at: tempRoot) }

        let touchedFiles = try await renderAndStageInstall(
            project: project,
            defaultBranch: defaultBranch,
            renderer: renderer,
            repoURL: repoURL
        )

        if try await hasStagedChanges(files: touchedFiles, cwd: repoURL) {
            try await commitAndPush(renderer: renderer, cwd: repoURL)
        }
        guard try await branchDiffersFromDefault(defaultBranch: defaultBranch, cwd: repoURL) else {
            return alreadyInstalledResult(script, defaultBranch: defaultBranch)
        }
        let pullRequestURL = try await pullRequestURL(
            project: project,
            renderer: renderer,
            tempRoot: tempRoot
        )
        return readyResult(script, pullRequestURL: pullRequestURL)
    }

    private func prepareRunnerForInstall(
        script: AutomationScript,
        project: CIProject,
        mode: AutomationScriptInstallMode
    ) async throws {
        _ = try await run(
            "NO_COLOR=1 gh auth status -h github.com", step: "Check GitHub CLI authentication")
        try validateRunnerLabelsSatisfiable(mode: mode, script: script, project: project)
    }

    private func renderAndStageInstall(
        project: CIProject,
        defaultBranch: String,
        renderer: AutomationScriptRenderer,
        repoURL: URL
    ) async throws -> [AutomationScriptFile] {
        try await clone(project: project, defaultBranch: defaultBranch, into: repoURL)
        let branchExists = await remoteBranchExists(renderer.branchName, cwd: repoURL)
        try await checkoutBranch(renderer.branchName, exists: branchExists, cwd: repoURL)
        let files = try renderer.renderedFiles()
        let changedFiles = try write(files, to: repoURL)
        try await stage(changedFiles, cwd: repoURL)
        return changedFiles
    }

    func remove(
        script: AutomationScript,
        project: CIProject,
        variableValues: [String: String]
    ) async throws -> AutomationScriptInstallResult {
        _ = try await run(
            "NO_COLOR=1 gh auth status -h github.com", step: "Check GitHub CLI authentication")
        let defaultBranch = try await defaultBranch(for: project)
        let renderer = AutomationScriptRenderer(
            script: script,
            project: project,
            variableValues: variableValues,
            defaultBranch: defaultBranch
        )
        try AutomationScriptValidator.validateForSave(script)

        let tempRoot = try temporaryRoot()
        let repoURL = try tempRoot.safelyAppendingPathComponent("repo", isDirectory: true)
        try fileManager.createDirectory(at: tempRoot, withIntermediateDirectories: true)
        defer { try? fileManager.removeItem(at: tempRoot) }

        try await clone(project: project, defaultBranch: defaultBranch, into: repoURL)
        let branchName = "ci-scope/remove-\(script.id)"
        let branchExists = await remoteBranchExists(branchName, cwd: repoURL)
        try await checkoutBranch(branchName, exists: branchExists, cwd: repoURL)
        let files = try renderer.renderedFiles()
        try await remove(files, cwd: repoURL)

        if try await hasStagedChanges(files: files, cwd: repoURL) {
            try await commitAndPushRemoval(script: script, branchName: branchName, cwd: repoURL)
        }
        guard try await branchDiffersFromDefault(defaultBranch: defaultBranch, cwd: repoURL) else {
            return alreadyRemovedResult(script, defaultBranch: defaultBranch)
        }
        let pullRequestURL = try await removalPullRequestURL(
            project: project,
            script: script,
            defaultBranch: defaultBranch,
            branchName: branchName,
            tempRoot: tempRoot
        )
        return removalReadyResult(script, pullRequestURL: pullRequestURL)
    }

    func defaultBranch(for project: CIProject) async throws -> String {
        let output = try await run(
            "gh repo view \(quoted(project.repositorySlug)) --json defaultBranchRef --jq '.defaultBranchRef.name'",
            step: "Read default branch"
        )
        let branch = output.trimmed
        guard !branch.isEmpty else {
            throw AutomationScriptError.invalidDefaultBranch(project.repositorySlug)
        }
        return branch
    }

    func clone(project: CIProject, defaultBranch: String, into repoURL: URL) async throws {
        _ = try await run(
            "gh repo clone \(quoted(project.repositorySlug)) \(quoted(repoURL.path)) -- --depth 1 --branch \(quoted(defaultBranch))",
            timeout: 180,
            step: "Clone repository"
        )
    }

    func remoteBranchExists(_ branch: String, cwd: URL) async -> Bool {
        let result = await shell("git ls-remote --exit-code --heads origin \(quoted(branch))", cwd: cwd)
        return result.exitCode == 0
    }

    func checkoutBranch(_ branch: String, exists: Bool, cwd: URL) async throws {
        if exists {
            try await checkoutExistingBranch(branch, cwd: cwd)
        } else {
            _ = try await run(
                "git checkout -B \(quoted(branch))", cwd: cwd, step: "Create install branch")
        }
    }

    private func checkoutExistingBranch(_ branch: String, cwd: URL) async throws {
        _ = try await run(
            "git fetch origin \(quoted("\(branch):refs/remotes/origin/\(branch)"))",
            cwd: cwd,
            timeout: 60,
            step: "Fetch install branch"
        )
        _ = try await run(
            "git checkout -B \(quoted(branch)) \(quoted("refs/remotes/origin/\(branch)"))",
            cwd: cwd,
            step: "Checkout install branch"
        )
    }

    func write(_ files: [AutomationScriptFile], to repoURL: URL) throws -> [AutomationScriptFile] {
        var written: [AutomationScriptFile] = []
        for file in files {
            let destinationURL = try repoURL.safelyAppendingPathComponent(file.destinationPath)
            if file.destinationPath == ".ci-scope.json" {
                let symlink = try destinationURL.resourceValues(forKeys: [.isSymbolicLinkKey]).isSymbolicLink ?? false
                guard !symlink else {
                    throw AutomationScriptError.invalidValue("The existing CI Scope manifest is a symlink; it was left unchanged.")
                }
                let contents = try mergingManifest(file.contents, at: destinationURL)
                try fileManager.createDirectory(
                    at: destinationURL.deletingLastPathComponent(), withIntermediateDirectories: true)
                try contents.write(to: destinationURL, atomically: true, encoding: .utf8)
                written.append(file)
                continue
            }
            if fileManager.fileExists(atPath: destinationURL.path) { continue }
            try fileManager.createDirectory(
                at: destinationURL.deletingLastPathComponent(),
                withIntermediateDirectories: true
            )
            try file.contents.write(to: destinationURL, atomically: true, encoding: .utf8)
            written.append(file)
        }
        return written
    }

    func stage(_ files: [AutomationScriptFile], cwd: URL) async throws {
        guard !files.isEmpty else { return }
        _ = try await run(stageCommand(for: files), cwd: cwd, step: "Stage automation files")
    }

    func remove(_ files: [AutomationScriptFile], cwd: URL) async throws {
        guard let manifest = files.first(where: { $0.destinationPath == ".ci-scope.json" }) else { return }
        let manifestURL = try cwd.safelyAppendingPathComponent(manifest.destinationPath)
        guard fileManager.fileExists(atPath: manifestURL.path) else { return }
        let currentData = try Data(contentsOf: manifestURL)
        let incomingData = Data(manifest.contents.utf8)
        _ = try CIScopeManifest.decode(currentData)
        _ = try CIScopeManifest.decode(incomingData)
        let current = try JSONSerialization.jsonObject(with: currentData) as? [String: Any]
        let incoming = try JSONSerialization.jsonObject(with: incomingData) as? [String: Any]
        guard let current, let incoming,
              let existingChecks = current["checks"] as? [[String: Any]],
              let incomingChecks = incoming["checks"] as? [[String: Any]] else {
            throw AutomationScriptError.invalidValue("The existing CI Scope manifest is invalid; it was left unchanged.")
        }
        let removedIDs = Set(incomingChecks.compactMap { $0["id"] as? String })
        let retained = existingChecks.filter { !removedIDs.contains($0["id"] as? String ?? "") }
        if retained.isEmpty {
            try fileManager.removeItem(at: manifestURL)
            _ = try await run("git rm -f --ignore-unmatch -- .ci-scope.json", cwd: cwd, step: "Remove gate registration")
        } else {
            var updated = current
            updated["checks"] = retained
            let data = try JSONSerialization.data(withJSONObject: updated, options: [.prettyPrinted, .sortedKeys])
            try data.write(to: manifestURL, options: .atomic)
            _ = try await run("git add -- .ci-scope.json", cwd: cwd, step: "Update gate registration")
        }
    }

    private func mergingManifest(_ incomingText: String, at url: URL) throws -> String {
        let incomingData = Data(incomingText.utf8)
        _ = try CIScopeManifest.decode(incomingData)
        let incoming = try JSONSerialization.jsonObject(with: incomingData) as? [String: Any]
        guard var incoming, let incomingChecks = incoming["checks"] as? [[String: Any]], !incomingChecks.isEmpty else {
            throw AutomationScriptError.invalidValue("The gate manifest to install is invalid.")
        }
        guard fileManager.fileExists(atPath: url.path) else {
            return incomingText
        }
        let existingData = try Data(contentsOf: url)
        _ = try CIScopeManifest.decode(existingData)
        let existing = try JSONSerialization.jsonObject(with: existingData) as? [String: Any]
        guard let existing, (existing["version"] as? Int) == 1,
              let existingChecks = existing["checks"] as? [[String: Any]] else {
            throw AutomationScriptError.invalidValue("The existing CI Scope manifest is invalid; it was left unchanged.")
        }
        var checks = existingChecks
        let existingIDs = Set(existingChecks.compactMap { $0["id"] as? String })
        checks.append(contentsOf: incomingChecks.filter { !existingIDs.contains($0["id"] as? String ?? "") })
        incoming["checks"] = checks
        let data = try JSONSerialization.data(withJSONObject: incoming, options: [.prettyPrinted, .sortedKeys])
        return String(decoding: data, as: UTF8.self) + "\n"
    }

    private func stageCommand(for files: [AutomationScriptFile]) -> String {
        let paths = files.map { quoted($0.destinationPath) }.joined(separator: " ")
        let executablePaths = files.filter(\.isExecutable).map { quoted($0.destinationPath) }
        let chmod =
            executablePaths.isEmpty ? "" : "chmod +x \(executablePaths.joined(separator: " "))\n"
        let stageExecutable =
            executablePaths.isEmpty
            ? "" : "git add -f --chmod=+x -- \(executablePaths.joined(separator: " "))\n"
        return "set -euo pipefail\n\(chmod)git add -f -- \(paths)\n\(stageExecutable)"
    }

    func hasStagedChanges(files: [AutomationScriptFile], cwd: URL) async throws -> Bool {
        guard !files.isEmpty else { return false }
        return try await diffHasChanges(
            "git diff --cached --quiet -- \(gitPaths(files))", cwd: cwd, step: "Check staged changes")
    }

    private func commitAndPush(renderer: AutomationScriptRenderer, cwd: URL) async throws {
        _ = try await run(
            """
            git -c user.name='CI Scope' -c user.email='ci-scope@users.noreply.github.com' commit -S -m \(quoted(renderer.commitMessage))
            git push --set-upstream origin \(quoted(renderer.branchName))
            """,
            cwd: cwd,
            timeout: 180,
            step: "Commit and push automation script"
        )
    }

    private func commitAndPushRemoval(script: AutomationScript, branchName: String, cwd: URL)
        async throws
    {
        _ = try await run(
            """
            git -c user.name='CI Scope' -c user.email='ci-scope@users.noreply.github.com' commit -S -m \(quoted("Remove \(script.title) automation"))
            git push --set-upstream origin \(quoted(branchName))
            """,
            cwd: cwd,
            timeout: 180,
            step: "Commit and push automation removal"
        )
    }

    func branchDiffersFromDefault(defaultBranch: String, cwd: URL) async throws -> Bool {
        try await diffHasChanges(
            "git diff --quiet \(quoted("refs/remotes/origin/\(defaultBranch)")) HEAD --",
            cwd: cwd,
            step: "Compare install branch with default branch"
        )
    }
}
