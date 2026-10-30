import Foundation

struct GitHubPullRequestHead: Decodable {
    let number: Int
    let title: String
    let htmlURL: String
    let head: Head

    struct Head: Decodable {
        let sha: String
        let ref: String
    }

    private enum CodingKeys: String, CodingKey {
        case number, title, head
        case htmlURL = "html_url"
    }
}

struct GitHubCheckRunsResponse: Decodable {
    let checkRuns: [GitHubCheckRun]

    private enum CodingKeys: String, CodingKey {
        case checkRuns = "check_runs"
    }
}

struct GitHubCheckRun: Decodable {
    let id: Int
    let name: String
    let status: String
    let conclusion: String?
    let headSHA: String?
    let startedAt: String?
    let completedAt: String?
    let createdAt: String
    let htmlURL: String?

    private enum CodingKeys: String, CodingKey {
        case id, name, status, conclusion
        case headSHA = "head_sha"
        case startedAt = "started_at"
        case completedAt = "completed_at"
        case createdAt = "created_at"
        case htmlURL = "html_url"
    }

    func projectRun(pullRequest: GitHubPullRequestHead, repositorySlug: String) -> GitHubRun {
        let fallbackURL = "https://github.com/\(repositorySlug)/pull/\(pullRequest.number)"
        let url = [htmlURL, pullRequest.htmlURL]
            .compactMap { value -> String? in
                guard let value, let parsed = URL(string: value), parsed.scheme == "https",
                    parsed.host == "github.com"
                else { return nil }
                return value
            }
            .first ?? fallbackURL
        let created = startedAt ?? createdAt
        return GitHubRun(
            databaseId: id,
            attempt: nil,
            status: status,
            conclusion: conclusion,
            displayTitle: pullRequest.title,
            workflowName: name,
            headBranch: pullRequest.head.ref,
            headSha: headSHA ?? pullRequest.head.sha,
            event: "pull_request",
            createdAt: created,
            updatedAt: completedAt ?? created,
            url: url
        )
    }
}
