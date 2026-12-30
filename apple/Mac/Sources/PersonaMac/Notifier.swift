import AppKit
import Foundation
import PersonaMacKit
import UserNotifications

/// Local notifications for cards that need the user, with Allow / Deny only on the permission cards a bare answer can
/// settle (`CardAnswers.quickPermission`, as the web's notification buttons): the same
/// `POST /api/v1/interactions/{id}/resolve` the web card uses. Any other card opens its session, and so does Allow
/// on an outward send card that has passed its `reconfirm_after` by the time it is clicked. Mirrors (`mirror_of`)
/// never notify twice.
@MainActor
final class Notifier: NSObject, UNUserNotificationCenterDelegate {
    private unowned let controller: AppController
    private var seen = Set<String>()
    var enabled = true

    private static let permissionCategory = "persona.permission"
    private static let cardCategory = "persona.card"

    init(controller: AppController) {
        self.controller = controller
    }

    func start() {
        guard Bundle.main.bundleIdentifier != nil else { return }
        let center = UNUserNotificationCenter.current()
        center.delegate = self
        let allow = UNNotificationAction(identifier: "allow", title: controller.l10n("Card.Allow"), options: [])
        let deny = UNNotificationAction(identifier: "deny", title: controller.l10n("Card.Deny"), options: [.destructive])
        center.setNotificationCategories([
            UNNotificationCategory(identifier: Self.permissionCategory, actions: [allow, deny], intentIdentifiers: []),
            UNNotificationCategory(identifier: Self.cardCategory, actions: [], intentIdentifiers: []),
        ])
        center.requestAuthorization(options: [.alert, .sound, .badge]) { _, _ in }
    }

    /// An `interaction` socket event carries the card (or a list of them); new cards notify once.
    func interactionEvent(_ json: Data) {
        guard enabled, Bundle.main.bundleIdentifier != nil,
              let object = try? JSONSerialization.jsonObject(with: json) as? [String: Any] else { return }
        let cards = (object["interactions"] as? [[String: Any]]) ?? [(object["interaction"] as? [String: Any]) ?? object]
        for card in cards {
            // like the web, no notification for a mirror or a card a task's supervisor holds (supervisor-held.ts)
            guard let id = card["id"] as? String, card["mirror_of"] == nil, !CardAnswers.supervisorHeld(card), !seen.contains(id) else { continue }
            seen.insert(id)
            let content = UNMutableNotificationContent()
            let title = (card["session_title"] as? String) ?? (card["task_title"] as? String) ?? "Persona"
            content.title = controller.l10n("Notify.NeedsYou", title)
            content.body = (card["tool_name"] as? String) ?? (card["kind"] as? String) ?? ""
            content.categoryIdentifier = CardAnswers.quickPermission(card) ? Self.permissionCategory : Self.cardCategory
            var info: [String: String] = ["id": id]
            // Kept for the click: the notification can be hours old when its Allow is pressed.
            if let reconfirmAfter = card["reconfirm_after"] as? String { info["reconfirm_after"] = reconfirmAfter }
            if let mid = card["machine_id"] as? String, let sid = card["session_id"] as? String { info["path"] = AppRoute.sessionPath(machineID: mid, sessionID: sid) }
            content.userInfo = info
            UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: id, content: content, trigger: nil))
        }
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, didReceive response: UNNotificationResponse,
                                            withCompletionHandler completionHandler: @escaping () -> Void) {
        let info = response.notification.request.content.userInfo
        let id = info["id"] as? String
        let path = info["path"] as? String
        let reconfirmAfter = info["reconfirm_after"] as? String
        let action = response.actionIdentifier
        Task { @MainActor in
            defer { completionHandler() }
            switch action {
            // Asked now, at the click: an outward send card past its `reconfirm_after` is not allowed from here but
            // opened, to be checked and confirmed on its card. Deny goes as before.
            case "allow" where !CardAnswers.needsSendReconfirm(reconfirmAfter), "deny":
                guard let id, let client = self.controller.client else { return }
                _ = try? await client.post("/api/v1/interactions/\(AppRoute.segment(id))/resolve", json: ["allow": action == "allow"])
            default:
                self.controller.window.show()
                if let path { self.controller.open(path: path) }
            }
        }
    }

    nonisolated func userNotificationCenter(_ center: UNUserNotificationCenter, willPresent notification: UNNotification,
                                            withCompletionHandler completionHandler: @escaping (UNNotificationPresentationOptions) -> Void) {
        completionHandler([.banner, .sound])
    }
}
