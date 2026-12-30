import Foundation
import XCTest
@testable import PersonaMacKit

final class CardAnswersTests: XCTestCase {
    private let plain: [String: Any] = ["id": "p1", "kind": "permission", "tool_name": "Bash", "summary": "npm test"]

    private func with(_ extra: [String: Any]) -> [String: Any] { plain.merging(extra) { _, new in new } }

    func testAPlainPermissionCardTakesOneTap() {
        XCTAssertTrue(CardAnswers.quickPermission(plain))
        XCTAssertTrue(CardAnswers.quickPermission(with([
            "fields": [Any](),
            "sender_options": [Any](),
            "delegating": false,
            "editable_text": NSNull(),
            "lint_report": ["lang": "zh", "hard_blocks": [Any](), "soft_hints": [["code": "EMOJI", "msg": "Avoid emoji"]]],
        ])))
    }

    func testCardsThatNeedInputOrAreHeldOpenTheirSession() {
        let refused: [(String, [String: Any])] = [
            ("fields", with(["fields": [["key": "password", "label": "Password"]]])),
            ("sender options", with(["sender_options": [["key": "me", "label": "Me"]]])),
            ("editable_text", with(["editable_text": "Draft reply"])),
            ("empty editable_text", with(["editable_text": ""])),
            ("voice lint hard blocks", with(["lint_report": ["lang": "zh", "hard_blocks": [["code": "POLARITY_FLIP", "msg": "Polarity changed"]]]])),
            ("secret_run", with(["tool_name": "secret_run"])),
            ("secret_handoff", with(["tool_name": "secret_handoff"])),
            ("command_input", with(["tool_name": "command_input"])),
            ("supervisor held", with(["delegating": true])),
            ("question", ["id": "q1", "kind": "question", "questions": [["question": "Which?"]]]),
            ("plan", ["id": "pl1", "kind": "plan", "plan": "1. Do it"]),
        ]
        for (name, card) in refused {
            XCTAssertFalse(CardAnswers.quickPermission(card), name)
        }
    }

    func testASendCardTakesOneTapOnlyBeforeItsReconfirmMoment() throws {
        let moment = "2026-01-05T08:30:00Z"
        let at = try XCTUnwrap(ISO8601DateFormatter().date(from: moment))
        let send = with(["tool_name": "message_send", "reconfirm_after": moment])

        XCTAssertTrue(CardAnswers.quickPermission(send, now: at.addingTimeInterval(-1)), "inside the window")
        XCTAssertFalse(CardAnswers.quickPermission(send, now: at), "at the moment itself")
        XCTAssertFalse(CardAnswers.quickPermission(send, now: at.addingTimeInterval(3600)), "a notification clicked an hour later")
        XCTAssertFalse(CardAnswers.quickPermission(send), "read against the clock when no time is given")

        // What the notification keeps of the card, asked again at the click.
        XCTAssertFalse(CardAnswers.needsSendReconfirm(moment, now: at.addingTimeInterval(-1)))
        XCTAssertTrue(CardAnswers.needsSendReconfirm(moment, now: at))
        XCTAssertFalse(CardAnswers.needsSendReconfirm("2026-01-05T08:30:00.5Z", now: at), "the hub's fractional seconds are read")
        XCTAssertTrue(CardAnswers.needsSendReconfirm("2026-01-05T08:30:00.5Z", now: at.addingTimeInterval(1)))

        // Every other card carries none; one that does not read as a time counts as reached.
        XCTAssertFalse(CardAnswers.needsSendReconfirm(nil, now: .distantFuture))
        XCTAssertFalse(CardAnswers.needsSendReconfirm(NSNull(), now: .distantFuture))
        XCTAssertTrue(CardAnswers.quickPermission(plain, now: .distantFuture))
        XCTAssertTrue(CardAnswers.quickPermission(with(["reconfirm_after": NSNull()]), now: .distantFuture))
        XCTAssertTrue(CardAnswers.needsSendReconfirm("soon", now: .distantPast))
        XCTAssertTrue(CardAnswers.needsSendReconfirm(12, now: .distantPast))
        XCTAssertFalse(CardAnswers.quickPermission(with(["reconfirm_after": "soon"]), now: .distantPast))
    }

    func testSupervisorHeldMatchesTheWeb() {
        XCTAssertTrue(CardAnswers.supervisorHeld(with(["delegating": true])))
        XCTAssertTrue(CardAnswers.supervisorHeld(["id": "pl1", "kind": "plan", "delegating": true]))
        XCTAssertTrue(CardAnswers.supervisorHeld(["id": "sc1", "kind": "screen", "delegating": true]))
        XCTAssertFalse(CardAnswers.supervisorHeld(["id": "q1", "kind": "question", "delegating": true]), "a delegating question is the assistant's own look")
        XCTAssertFalse(CardAnswers.supervisorHeld(plain))
        XCTAssertFalse(CardAnswers.supervisorHeld(with(["delegating": false])))
    }
}
