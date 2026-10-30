import Foundation

enum UnifiedChecksError: LocalizedError {
    case unsupportedManifestVersion
    case emptyManifest
    case duplicateCheckID

    var errorDescription: String? {
        switch self {
        case .unsupportedManifestVersion: "Unsupported .ci-scope.json version."
        case .emptyManifest: ".ci-scope.json contains no checks."
        case .duplicateCheckID: ".ci-scope.json contains duplicate check IDs."
        }
    }
}
