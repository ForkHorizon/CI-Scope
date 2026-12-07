// One card per project: a new state for a project already on screen replaces its card instead of stacking.
import XCTest
@testable import CI_Scope

@MainActor
final class ToastCenterXCTest: XCTestCase {
    func testSameKeyReplacesCardInPlaceAndOtherKeysStack() {
        let center = ToastCenter()
        center.post(Toast(kind: .queued, title: "A #1", detail: "", key: "job:A"), preview: true)
        center.post(Toast(kind: .queued, title: "B #2", detail: "", key: "job:B"), preview: true)
        let first = center.toasts.last!
        center.post(Toast(kind: .running, title: "A #1", detail: "", key: "job:A"), preview: true)

        XCTAssertEqual(center.toasts.map(\.title), ["B #2", "A #1"])
        let updated = center.toasts.last!
        XCTAssertEqual(updated.id, first.id)
        XCTAssertEqual(updated.kind, .running)
        XCTAssertNotEqual(updated.revision, first.revision)
    }
}
