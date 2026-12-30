import Foundation
import Testing
@testable import Persona
import PersonaWire

@MainActor
struct OutboundSenderApprovalTests {
    private let botOption = SenderOption(
        key: "larkcli:bot",
        label: "Alpha Bot",
        detail: "Workspace bot account",
        connector: "larkcli",
        identity: "bot",
        chatScope: "group"
    )
    private let disabledBotOption = SenderOption(
        key: "larkcli:bot",
        label: "Alpha Bot",
        detail: "Workspace bot account",
        connector: "larkcli",
        identity: "bot",
        chatScope: "group",
        disabled: true,
        unavailableReason: "Bot is not in this group"
    )
    private let userOption = SenderOption(
        key: "lark:user",
        label: "Personal Account",
        detail: "Direct account",
        connector: "lark",
        identity: "user",
        chatScope: "owner_dm",
        hint: "Recipients will see this as sent by you."
    )
    private let disabledUserOption = SenderOption(
        key: "lark:user",
        label: "Personal Account",
        detail: "Direct account",
        connector: "lark",
        identity: "user",
        chatScope: "owner_dm",
        disabled: true,
        unavailableReason: "Account is signed out"
    )

    @Test func interactionSenderOptionsAndEditableTextRoundTrip() throws {
        let json = """
        {
          "id": "ix_sender_1",
          "machine_id": "m1",
          "session_id": "s1",
          "kind": "permission",
          "tool_name": "message_send",
          "summary": "Send update to sample chat",
          "editable_text": "Original draft text",
          "default_sender": "larkcli:bot",
          "sender_options": [
            {
              "key": "larkcli:bot",
              "label": "Alpha Bot",
              "detail": "Workspace bot",
              "connector": "larkcli",
              "identity": "bot",
              "chat_scope": "group",
              "disabled": false
            },
            {
              "key": "lark:user",
              "label": "Personal Account",
              "connector": "lark",
              "identity": "user",
              "chat_scope": "owner_dm",
              "disabled": true,
              "unavailable_reason": "Signed out",
              "hint": "Sends as you"
            }
          ]
        }
        """
        let decoded = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
        #expect(decoded.hasSenderOptions)
        #expect(decoded.hasEditableText)
        #expect(decoded.requiresInteractiveApproval)
        #expect(decoded.requiresInput)
        #expect(!decoded.requiresFieldInput)
        #expect(decoded.defaultSender == "larkcli:bot")
        #expect(decoded.editableText == "Original draft text")
        #expect(decoded.senderOptions?.count == 2)
        #expect(decoded.senderOptions?[0].isAvailable == true)
        #expect(decoded.senderOptions?[1].isDisabled == true)
        #expect(decoded.senderOptions?[1].unavailableReason == "Signed out")
        #expect(decoded.senderOptions?[1].chatScope == "owner_dm")
        #expect(decoded.senderOptions?[1].isUserIdentity == true)

        let reencoded = try JSON.encoder.encode(decoded)
        let reparsed = try JSON.decoder.decode(Interaction.self, from: reencoded)
        #expect(reparsed.senderOptions == decoded.senderOptions)
        #expect(reparsed.defaultSender == decoded.defaultSender)
        #expect(reparsed.editableText == decoded.editableText)
    }

    @Test func resolutionEncodingStripsSenderAndEditedTextOnDenyAndAlways() throws {
        let allow = Resolution.permissionAllow(always: false, selectedSender: "larkcli:bot", editedText: "Revised text")
        let allowObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(allow)) as? [String: Any])
        #expect(allowObj["allow"] as? Bool == true)
        #expect(allowObj["selected_sender"] as? String == "larkcli:bot")
        #expect(allowObj["edited_text"] as? String == "Revised text")
        #expect(allowObj["always"] == nil)

        // Even if constructed directly with polluted fields, deny/always/dismiss/cancel must never emit them on the wire.
        let pollutedDeny = Resolution(allow: false, message: "Not now", selectedSender: "lark:user", editedText: "Should drop")
        let denyObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(pollutedDeny)) as? [String: Any])
        #expect(denyObj["allow"] as? Bool == false)
        #expect(denyObj["message"] as? String == "Not now")
        #expect(denyObj["selected_sender"] == nil)
        #expect(denyObj["edited_text"] == nil)

        let pollutedAlways = Resolution(allow: true, always: true, selectedSender: "larkcli:bot", editedText: "Should drop")
        let alwaysObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(pollutedAlways)) as? [String: Any])
        #expect(alwaysObj["always"] as? Bool == true)
        #expect(alwaysObj["selected_sender"] == nil)
        #expect(alwaysObj["edited_text"] == nil)

        let blankEdited = Resolution(allow: true, selectedSender: "  ", editedText: "   ")
        let blankObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(blankEdited)) as? [String: Any])
        #expect(blankObj["selected_sender"] == nil)
        #expect(blankObj["edited_text"] == nil)
    }

    @Test func nonAutoPromotionNeverPromotesPersonalIdentityWhenDefaultEmptyOrDisabled() {
        // Case 1: empty default with available bot + personal option -> must NOT silently select either.
        var emptyDefault = OutboundSenderSelectionState(
            scopeKey: "ix_1",
            options: [botOption, userOption],
            defaultSender: nil
        )
        #expect(emptyDefault.selected == nil)
        #expect(!emptyDefault.canSend)
        #expect(emptyDefault.needsExplicitPick)
        #expect(emptyDefault.effectiveSelected == nil)
        #expect(!emptyDefault.showsPersonalSendCue)
        #expect(emptyDefault.blockingHint(forApproval: true) == String(localized: "Choose an available sender before allowing."))

        // Explicit pick of personal account enables send and turns on personal-send cue.
        emptyDefault.select("lark:user")
        #expect(emptyDefault.canSend)
        #expect(emptyDefault.effectiveSelected == "lark:user")
        #expect(emptyDefault.showsPersonalSendCue)

        // Case 2: disabled default bot with available personal account -> NEVER auto-promotes personal account!
        var disabledDefault = OutboundSenderSelectionState(
            scopeKey: "ix_2",
            options: [disabledBotOption, userOption],
            defaultSender: "larkcli:bot"
        )
        #expect(disabledDefault.selectedKey == "larkcli:bot")
        #expect(disabledDefault.isSelectedDisabled)
        #expect(!disabledDefault.canSend)
        #expect(disabledDefault.effectiveSelected == nil)
        #expect(!disabledDefault.showsPersonalSendCue)
        #expect(disabledDefault.blockingHint(forApproval: true) == String(localized: "Choose another available sender to allow."))

        // Trying to select a disabled option is ignored.
        disabledDefault.select("larkcli:bot")
        #expect(!disabledDefault.canSend)

        // Explicit user selection succeeds.
        disabledDefault.select("lark:user")
        #expect(disabledDefault.canSend)
        #expect(disabledDefault.effectiveSelected == "lark:user")
        #expect(disabledDefault.showsPersonalSendCue)

        // Case 3: all options disabled -> blocks allow with clear explanation.
        let allDisabled = OutboundSenderSelectionState(
            scopeKey: "ix_3",
            options: [disabledBotOption, disabledUserOption],
            defaultSender: "larkcli:bot"
        )
        #expect(allDisabled.allDisabled)
        #expect(!allDisabled.canSend)
        #expect(allDisabled.blockingHint(forApproval: true) == String(localized: "No sender is currently available. You can deny this request."))
    }

    @Test func senderOptionsHideAlwaysAndEditableTextOnlySendsWhenChanged() {
        let ixWithSenders = Interaction(
            id: "ix_senders",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            senderOptions: [botOption, userOption],
            defaultSender: "larkcli:bot",
            editableText: "Hello team"
        )
        #expect(!ixWithSenders.offersAlways)
        #expect(!BUIPermissionForm.choices(ixWithSenders).contains { $0.label == String(localized: "Always Allow in Session") })

        var draft = PermissionApprovalDraft(interaction: ixWithSenders)
        #expect(draft.canAllow)
        #expect(!draft.textChanged)
        #expect(!draft.offersAlways(for: ixWithSenders, baseOffersAlways: true))

        // Unmodified editable_text must NOT send edited_text.
        let unchangedAllow = draft.allowResolution(for: ixWithSenders)
        #expect(unchangedAllow?.allow == true)
        #expect(unchangedAllow?.selectedSender == "larkcli:bot")
        #expect(unchangedAllow?.editedText == nil)

        // Modified text sends edited_text and never allows Always.
        draft.editedText = "Updated hello team"
        #expect(draft.textChanged)
        let editedAllow = draft.allowResolution(for: ixWithSenders)
        #expect(editedAllow?.editedText == "Updated hello team")
        #expect(draft.allowResolution(always: true, for: ixWithSenders, baseOffersAlways: true) == nil)

        // Blank edited text disables Allow.
        draft.editedText = "   "
        #expect(draft.editedTextEmpty)
        #expect(!draft.canAllow)
        #expect(draft.allowResolution(for: ixWithSenders) == nil)

        // Deny with reason blocks Allow and strips selected_sender / edited_text.
        draft.editedText = "Updated hello team"
        draft.denyReason = "Wrong recipient"
        #expect(!draft.canAllow)
        let deny = draft.denyResolution()
        #expect(deny.allow == false)
        #expect(deny.message == "Wrong recipient")
        #expect(deny.selectedSender == nil)
        #expect(deny.editedText == nil)

        // Editable card without sender_options keeps Always only while text is unedited.
        let editableOnly = Interaction(
            id: "ix_edit_only",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            editableText: "Initial body"
        )
        #expect(editableOnly.offersAlways)
        var editDraft = PermissionApprovalDraft(interaction: editableOnly)
        #expect(editDraft.offersAlways(for: editableOnly, baseOffersAlways: editableOnly.offersAlways))
        editDraft.editedText = "Modified body"
        #expect(!editDraft.offersAlways(for: editableOnly, baseOffersAlways: editableOnly.offersAlways))

        // Exact-phrase owner approval is disabled once editable_text is changed or sender deviates from default.
        let proposal = Interaction(
            id: "ix_prop",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            senderOptions: [botOption, userOption],
            defaultSender: "larkcli:bot",
            editableText: "Original proposal",
            approvalBatchID: "batch_1",
            ownerProposal: true,
            ownerApprovalPhrases: ["Send it"]
        )
        var propDraft = PermissionApprovalDraft(interaction: proposal)
        #expect(propDraft.canUseOwnerApprovalPhrase(for: proposal))
        propDraft.editedText = "Edited proposal"
        #expect(!propDraft.canUseOwnerApprovalPhrase(for: proposal))
        propDraft.editedText = "Original proposal"
        #expect(propDraft.canUseOwnerApprovalPhrase(for: proposal))
        propDraft.senderSelection.select("lark:user")
        #expect(!propDraft.canUseOwnerApprovalPhrase(for: proposal))
    }

    @Test func quickApprovalGuardsBlockOneTapAllowAcrossAllSurfaces() {
        let folder = FileManager.default.temporaryDirectory.appending(path: "sender-quick-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let ix = Interaction(
            id: "ix_quick",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            senderOptions: [disabledBotOption, userOption],
            defaultSender: "larkcli:bot",
            editableText: "Draft"
        )
        #expect(ix.requiresInput)
        #expect(!ix.requiresFieldInput)
        // Siri / Action button refuses one-tap approval.
        #expect(ApproveFirstIntent.resolution(for: ix) == nil)
        // Notification Allow is blocked for this card while Deny remains allowed.
        #expect(!NotificationActions.answerable(ix.id, action: NotificationActions.allow, among: [ix]))
        #expect(NotificationActions.answerable(ix.id, action: NotificationActions.deny, among: [ix]))
        // Watch projection retains requiresInput so Watch hides Allow.
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.replaceInteractions("", [ix])
        let watchCard = model.watchSummary().interactions.first { $0.id == ix.id }
        #expect(watchCard?.requiresInput == true)
    }

    @Test func answeredLinesEchoSelectedSenderAndEditedTagAndDenyReason() {
        let ix = Interaction(
            id: "ix_ans",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            senderOptions: [botOption, userOption],
            defaultSender: "larkcli:bot",
            editableText: "Draft"
        )
        let allowedBot = Answered.answerLines(ix, Resolution.permissionAllow(selectedSender: "larkcli:bot"))
        #expect(allowedBot == [AnswerLine(label: "", answer: "\(String(localized: "Allow [Notification Actions ce7ef2]")) · Alpha Bot")])

        let allowedEditedUser = Answered.answerLines(ix, Resolution.permissionAllow(selectedSender: "lark:user", editedText: "Edited"))
        #expect(allowedEditedUser == [AnswerLine(label: "", answer: "\(String(localized: "Allowed (edited)")) · Personal Account")])

        let fallbackDefault = Answered.answerLines(ix, Resolution(allow: true))
        #expect(fallbackDefault == [AnswerLine(label: "", answer: "\(String(localized: "Allow [Notification Actions ce7ef2]")) · Alpha Bot")])

        let deniedWithReason = Answered.answerLines(ix, Resolution.permissionDeny(message: "Wait for review"))
        #expect(deniedWithReason == [AnswerLine(label: "", answer: String(localized: "Denied: \("Wait for review")"))])
    }

    @Test func localizedErrorMappingReplacesRawServerValidationErrors() {
        let invalidSender = APIError(status: 400, message: "selected_sender is invalid or unavailable for this card")
        let senderText = OutboundSenderError.localizedMessage(for: invalidSender)
        #expect(senderText == String(localized: "That sender is no longer available. Choose an available sender and try again."))
        #expect(invalidSender.businessMessage == senderText)
        #expect(IntentFailure.sentence(for: invalidSender) == senderText)
        #expect(OutboundSenderError.isSenderInvalidationError(invalidSender))

        let invalidEdit = APIError(status: 400, message: "edited_text requires an editable permission card and a plain allow")
        let editText = OutboundSenderError.localizedMessage(for: invalidEdit)
        #expect(editText == String(localized: "The edited message couldn't be accepted. Check the text and try allowing again."))
        #expect(invalidEdit.businessMessage == editText)

        let botNotInChat = APIError(status: 400, message: "bot not in chat", fields: ["code": "inbox_bot_not_in_chat"])
        #expect(OutboundSenderError.isSenderInvalidationError(botNotInChat))
        #expect(OutboundSenderError.localizedMessage(for: botNotInChat) == String(localized: "The bot isn't in this chat, so it can't send here. Choose another available sender."))

        let ackRequired = APIError(status: 400, message: "ack required", fields: ["code": "voice_lint_ack_required"])
        let ackText = OutboundSenderError.localizedMessage(for: ackRequired)
        #expect(ackText == String(localized: "Confirm the warnings above or edit the message before sending."))
        #expect(ackRequired.businessMessage == ackText)
        #expect(IntentFailure.sentence(for: ackRequired) == ackText)
        #expect(!OutboundSenderError.isSenderInvalidationError(ackRequired))

        // HTTP 409 approved_text_mismatch must localize even though status != 400.
        let mismatch409 = APIError(status: 409, message: "approved text mismatch", fields: ["code": "approved_text_mismatch"])
        let mismatchText = OutboundSenderError.localizedMessage(for: mismatch409)
        #expect(mismatchText == String(localized: "The message changed before approval completed. Review the latest draft and try again."))
        #expect(mismatch409.businessMessage == mismatchText)
        #expect(IntentFailure.sentence(for: mismatch409) == mismatchText)

        let mismatch409MessageOnly = APIError(status: 409, message: "approved_text_mismatch: stale hash")
        #expect(OutboundSenderError.localizedMessage(for: mismatch409MessageOnly) == mismatchText)

        let invalidReason = APIError(status: 400, message: "invalid edit reason", fields: ["code": "invalid_edit_reason"])
        let reasonText = OutboundSenderError.localizedMessage(for: invalidReason)
        #expect(reasonText == String(localized: "The selected reason does not apply to this action."))
        #expect(invalidReason.businessMessage == reasonText)
    }

    @Test func outboundDraftHashMatchesCrossPlatformVectors() {
        #expect(OutboundDraftHash.sha256Hex("") == "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")
        #expect(OutboundDraftHash.sha256Hex("abc") == "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad")
        let multilineExpected = "61f8655a9b219b9ce122c6c7cd59ad09feac38240699cfec8d0c9b1e81a748ab"
        #expect(OutboundDraftHash.sha256Hex("第一行\r\n第二行") == multilineExpected) // i18n-ignore: canonical SHA-256 vector
        #expect(OutboundDraftHash.sha256Hex("第一行\r第二行") == multilineExpected) // i18n-ignore: canonical SHA-256 vector
        #expect(OutboundDraftHash.sha256Hex("第一行\n第二行") == multilineExpected) // i18n-ignore: canonical SHA-256 vector
        #expect(OutboundDraftHash.sha256Hex("Ship 🚀🎉 now") == "a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d")
        #expect(OutboundDraftHash.normalizeLineEndings("a\r\r\nb\rc") == "a\n\nb\nc")
    }

    @Test func interactionVoiceLintDecodeEncodeAndMalformedResilience() throws {
        let json = """
        {
          "id": "ix_vl_1",
          "machine_id": "m1",
          "session_id": "s1",
          "kind": "permission",
          "tool_name": "message_send",
          "editable_text": "We will ship tomorrow",
          "draft_sha256": "deadbeef",
          "lint_report": {
            "lang": "en",
            "hard_blocks": [
              {
                "code": "UNPROMPTED_COMMITMENT",
                "msg": "Draft adds a commitment not in the source",
                "source_clause": "Looking into it",
                "out_clause": "We will ship tomorrow"
              }
            ],
            "soft_hints": [
              { "code": "EN_MSG_LONG", "msg": "Draft is slightly long" }
            ],
            "auto_fixes": ["cjk_latin_space", "trailing_period"]
          }
        }
        """
        let decoded = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
        #expect(decoded.hasVoiceLintHardBlocks)
        #expect(decoded.hasVoiceLintDiagnostics)
        #expect(decoded.hasDraftSHA256)
        #expect(decoded.requiresInteractiveApproval)
        #expect(decoded.usesOutboundPermissionForm)
        #expect(decoded.requiresInput)
        #expect(!decoded.offersAlways)
        #expect(!BUIPermissionForm.choices(decoded).contains { $0.label == String(localized: "Always Allow in Session") })
        #expect(decoded.draftSHA256 == "deadbeef")
        #expect(decoded.lintReport?.lang == .en)
        #expect(decoded.lintReport?.hardBlocks?.count == 1)
        #expect(decoded.lintReport?.hardBlocks?.first?.code == .UNPROMPTEDCOMMITMENT)
        #expect(decoded.lintReport?.hardBlocks?.first?.sourceClause == "Looking into it")
        #expect(decoded.lintReport?.hardBlocks?.first?.outClause == "We will ship tomorrow")
        #expect(decoded.lintReport?.softHints?.first?.code == .ENMSGLONG)
        #expect(decoded.lintReport?.autoFixes == [.cjkLatinSpace, .trailingPeriod])

        let reencoded = try JSON.encoder.encode(decoded)
        let reparsed = try JSON.decoder.decode(Interaction.self, from: reencoded)
        #expect(reparsed.lintReport == decoded.lintReport)
        #expect(reparsed.draftSHA256 == decoded.draftSHA256)

        // Malformed lint_report must never drop the interaction card.
        let malformedJSON = """
        {
          "id": "ix_vl_bad",
          "machine_id": "m1",
          "session_id": "s1",
          "kind": "permission",
          "tool_name": "message_send",
          "lint_report": "not-an-object",
          "draft_sha256": 12345
        }
        """
        let resilient = try JSON.decoder.decode(Interaction.self, from: Data(malformedJSON.utf8))
        #expect(resilient.id == "ix_vl_bad")
        #expect(resilient.lintReport == nil)
        #expect(resilient.draftSHA256 == nil)
        #expect(!resilient.hasVoiceLintHardBlocks)
        #expect(!resilient.hasVoiceLintDiagnostics)
    }

    @Test func voiceLintHardBlocksAndDiagnosticsBlockOneTapAllowAcrossSurfaces() {
        let folder = FileManager.default.temporaryDirectory.appending(path: "voice-lint-quick-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        let hardBlockIX = Interaction(
            id: "ix_vl_hard",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            lintReport: VoiceLintReport(
                lang: .en,
                hardBlocks: [VoiceLintHardBlock(code: .POLARITYFLIP, msg: "Polarity flipped")]
            )
        )
        #expect(hardBlockIX.requiresInteractiveApproval)
        #expect(hardBlockIX.usesOutboundPermissionForm)
        #expect(hardBlockIX.requiresInput)
        #expect(ApproveFirstIntent.resolution(for: hardBlockIX) == nil)
        #expect(!NotificationActions.answerable(hardBlockIX.id, action: NotificationActions.allow, among: [hardBlockIX]))
        #expect(NotificationActions.answerable(hardBlockIX.id, action: NotificationActions.deny, among: [hardBlockIX]))

        // Non-blocking soft hints alone keep 1-tap approval open across surfaces while routing in-chat to OutboundPermissionForm.
        let softHintIX = Interaction(
            id: "ix_vl_soft",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            lintReport: VoiceLintReport(
                lang: .zh,
                softHints: [VoiceLintSoftHint(code: .EMOJI, msg: "Contains emoji")]
            )
        )
        #expect(!softHintIX.hasVoiceLintHardBlocks)
        #expect(softHintIX.hasVoiceLintDiagnostics)
        #expect(softHintIX.usesOutboundPermissionForm)
        #expect(!softHintIX.requiresInteractiveApproval)
        #expect(!softHintIX.requiresInput)
        #expect(softHintIX.offersAlways)
        #expect(ApproveFirstIntent.resolution(for: softHintIX) != nil)
        #expect(NotificationActions.answerable(softHintIX.id, action: NotificationActions.allow, among: [softHintIX]))

        // A card with draft_sha256 only routes in-chat to OutboundPermissionForm without blocking 1-tap approval.
        let hashOnlyQuickIX = Interaction(
            id: "ix_vl_hash_only",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            draftSHA256: "abcdef01"
        )
        #expect(hashOnlyQuickIX.hasDraftSHA256)
        #expect(hashOnlyQuickIX.usesOutboundPermissionForm)
        #expect(!hashOnlyQuickIX.requiresInteractiveApproval)
        #expect(!hashOnlyQuickIX.requiresInput)

        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.replaceInteractions("", [hardBlockIX, softHintIX])
        let watchCards = model.watchSummary().interactions
        #expect(watchCards.first { $0.id == hardBlockIX.id }?.requiresInput == true)
        #expect(watchCards.first { $0.id == softHintIX.id }?.requiresInput == false)
    }

    @Test func resolutionEncodingEnforcesVoiceGateWireRules() throws {
        // Plain edited allow with ack + sha + edit_reason encodes all fields.
        let editedAllow = Resolution.permissionAllow(
            always: false,
            selectedSender: "larkcli:bot",
            editedText: "Updated copy",
            ackHardBlocks: true,
            approvedTextSHA256: "abc123",
            editReason: .factError
        )
        let editedObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(editedAllow)) as? [String: Any])
        #expect(editedObj["allow"] as? Bool == true)
        #expect(editedObj["selected_sender"] as? String == "larkcli:bot")
        #expect(editedObj["edited_text"] as? String == "Updated copy")
        #expect(editedObj["ack_hard_blocks"] as? Bool == true)
        #expect(editedObj["approved_text_sha256"] as? String == "abc123")
        #expect(editedObj["edit_reason"] as? String == "fact_error")

        // Unedited allow strips edit_reason and false ack_hard_blocks, keeps approved_text_sha256.
        let uneditedAllow = Resolution(
            allow: true,
            ackHardBlocks: false,
            approvedTextSHA256: "abc123",
            editReason: .tone
        )
        let uneditedObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(uneditedAllow)) as? [String: Any])
        #expect(uneditedObj["approved_text_sha256"] as? String == "abc123")
        #expect(uneditedObj["ack_hard_blocks"] == nil)
        #expect(uneditedObj["edit_reason"] == nil)

        // Always clears all outbound voice-gate fields.
        let pollutedAlways = Resolution(
            allow: true,
            always: true,
            selectedSender: "larkcli:bot",
            editedText: "Changed",
            ackHardBlocks: true,
            approvedTextSHA256: "abc123",
            editReason: .tooLong
        )
        let alwaysObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(pollutedAlways)) as? [String: Any])
        #expect(alwaysObj["always"] as? Bool == true)
        #expect(alwaysObj["selected_sender"] == nil)
        #expect(alwaysObj["edited_text"] == nil)
        #expect(alwaysObj["ack_hard_blocks"] == nil)
        #expect(alwaysObj["approved_text_sha256"] == nil)
        #expect(alwaysObj["edit_reason"] == nil)

        // Deny keeps edit_reason and message, strips ack_hard_blocks / approved_text_sha256 / sender / edited_text.
        let pollutedDeny = Resolution(
            allow: false,
            message: "Needs rewrite",
            selectedSender: "lark:user",
            editedText: "Dropped",
            ackHardBlocks: true,
            approvedTextSHA256: "abc123",
            editReason: .overstepped
        )
        let denyObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(pollutedDeny)) as? [String: Any])
        #expect(denyObj["allow"] as? Bool == false)
        #expect(denyObj["message"] as? String == "Needs rewrite")
        #expect(denyObj["edit_reason"] as? String == "overstepped")
        #expect(denyObj["selected_sender"] == nil)
        #expect(denyObj["edited_text"] == nil)
        #expect(denyObj["ack_hard_blocks"] == nil)
        #expect(denyObj["approved_text_sha256"] == nil)

        // Dismiss and cancel never emit any outbound voice-gate fields, including edit_reason.
        let pollutedDismiss = Resolution(dismiss: true, ackHardBlocks: true, approvedTextSHA256: "abc123", editReason: .other)
        let dismissObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(pollutedDismiss)) as? [String: Any])
        #expect(dismissObj["dismiss"] as? Bool == true)
        #expect(dismissObj["ack_hard_blocks"] == nil)
        #expect(dismissObj["approved_text_sha256"] == nil)
        #expect(dismissObj["edit_reason"] == nil)

        let pollutedCancel = Resolution(cancel: true, ackHardBlocks: true, approvedTextSHA256: "abc123", editReason: .other)
        let cancelObj = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(pollutedCancel)) as? [String: Any])
        #expect(cancelObj["cancel"] as? Bool == true)
        #expect(cancelObj["ack_hard_blocks"] == nil)
        #expect(cancelObj["approved_text_sha256"] == nil)
        #expect(cancelObj["edit_reason"] == nil)
    }

    @Test func permissionApprovalDraftVoiceGateStateMachine() {
        let original = "第一行\n第二行" // i18n-ignore: canonical CRLF test fixture
        let originalSHA = OutboundDraftHash.sha256Hex(original)
        let hardBlock = VoiceLintHardBlock(code: .NEWNUMBER, msg: "Unverified number", sourceClause: "10", outClause: "20")
        let ix = Interaction(
            id: "ix_vg_1",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            editableText: original,
            lintReport: VoiceLintReport(lang: .zh, hardBlocks: [hardBlock]),
            draftSHA256: originalSHA,
            approvalBatchID: "batch_1",
            ownerProposal: true,
            ownerApprovalPhrases: ["Send it"]
        )

        var draft = PermissionApprovalDraft(interaction: ix)
        #expect(draft.hasVoiceLintHardBlocks)
        #expect(!draft.canAllow)
        #expect(!draft.showsEditReasonChips)
        #expect(!draft.offersAlways(for: ix, baseOffersAlways: true))
        #expect(!draft.canUseOwnerApprovalPhrase(for: ix))
        #expect(draft.allowResolution(for: ix) == nil)

        // Checking ack unlocks Allow (not Always, not exact-phrase reply) and emits ack + canonical SHA.
        draft.ackHardBlocks = true
        #expect(draft.canAllow)
        #expect(!draft.offersAlways(for: ix, baseOffersAlways: true))
        #expect(!draft.canUseOwnerApprovalPhrase(for: ix))
        let ackedAllow = draft.allowResolution(for: ix)
        #expect(ackedAllow?.allow == true)
        #expect(ackedAllow?.ackHardBlocks == true)
        #expect(ackedAllow?.approvedTextSHA256 == originalSHA)
        #expect(ackedAllow?.editedText == nil)
        #expect(ackedAllow?.editReason == nil)

        // Any edit resets ackHardBlocks, unlocks Allow via textChanged, and shows edit-reason chips.
        draft.editedText = "Revised line"
        #expect(!draft.ackHardBlocks)
        #expect(draft.textChanged)
        #expect(draft.canAllow)
        #expect(draft.showsEditReasonChips)
        draft.editReason = .factError
        let editedAllow = draft.allowResolution(for: ix)
        #expect(editedAllow?.editedText == "Revised line")
        #expect(editedAllow?.ackHardBlocks == nil)
        #expect(editedAllow?.approvedTextSHA256 == OutboundDraftHash.sha256Hex("Revised line"))
        #expect(editedAllow?.editReason == .factError)

        // Re-acking after editing includes ack_hard_blocks alongside edited_text.
        draft.ackHardBlocks = true
        let editedAckedAllow = draft.allowResolution(for: ix)
        #expect(editedAckedAllow?.ackHardBlocks == true)
        #expect(editedAckedAllow?.editedText == "Revised line")

        // Reverting to CRLF-equivalent text resets ackHardBlocks, clears textChanged + editReason, and re-locks Allow.
        draft.editedText = "第一行\r\n第二行" // i18n-ignore: canonical CRLF test fixture
        #expect(!draft.ackHardBlocks)
        #expect(!draft.textChanged)
        #expect(!draft.showsEditReasonChips)
        #expect(draft.editReason == nil)
        #expect(!draft.canAllow)

        // Reset button path behaves identically: resets ackHardBlocks and clears editReason.
        draft.editedText = "Another edit"
        draft.editReason = .tooLong
        draft.ackHardBlocks = true
        draft.editedText = draft.originalEditableText ?? ""
        #expect(!draft.ackHardBlocks)
        #expect(!draft.textChanged)
        #expect(draft.editReason == nil)
        #expect(!draft.canAllow)

        // Opening deny reason shows chips; picking a reason sends it on Deny, never on unedited Allow.
        draft.showingDenyReason = true
        #expect(draft.showsEditReasonChips)
        draft.editReason = .tone
        draft.ackHardBlocks = true
        #expect(draft.allowResolution(for: ix)?.editReason == nil)
        let denyWithChip = draft.denyResolution()
        #expect(denyWithChip.allow == false)
        #expect(denyWithChip.editReason == .tone)
        #expect(denyWithChip.ackHardBlocks == nil)
        #expect(denyWithChip.approvedTextSHA256 == nil)

        // Closing deny reason without text change or note clears editReason.
        draft.showingDenyReason = false
        #expect(!draft.showsEditReasonChips)
        #expect(draft.editReason == nil)

        // Server sync resets ackHardBlocks when lintReport or draftSHA256 changes.
        draft.ackHardBlocks = true
        var sameLintIX = ix
        sameLintIX.summary = "Updated summary only"
        draft.sync(with: sameLintIX)
        #expect(draft.ackHardBlocks)

        var newHashIX = ix
        newHashIX.draftSHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
        draft.sync(with: newHashIX)
        #expect(!draft.ackHardBlocks)

        // In-place server update of editableText while locally edited preserves the local edit, updates originalEditableText,
        // resets ackHardBlocks, and ensures Reset reverts to the NEW server draft instead of the stale one.
        draft.editedText = "Owner local edit"
        draft.editReason = .tone
        draft.ackHardBlocks = true
        var updatedTextIX = newHashIX
        updatedTextIX.editableText = "Fresh server draft"
        draft.sync(with: updatedTextIX)
        #expect(draft.originalEditableText == "Fresh server draft")
        #expect(draft.editedText == "Owner local edit")
        #expect(draft.textChanged)
        #expect(!draft.ackHardBlocks)
        draft.editedText = draft.originalEditableText ?? ""
        #expect(draft.editedText == "Fresh server draft")
        #expect(!draft.textChanged)
        #expect(draft.editReason == nil)
        #expect(!draft.canAllow)

        // When a server editableText update matches the user's local edit, textChanged becomes false and editReason clears.
        draft.editedText = "Synced server text"
        draft.editReason = .tooLong
        var matchingServerIX = updatedTextIX
        matchingServerIX.editableText = "Synced server text"
        draft.sync(with: matchingServerIX)
        #expect(!draft.textChanged)
        #expect(draft.editReason == nil)

        // Occurrence change with the same id resets the entire draft (ack, edit, reason).
        draft.editedText = "Local edit"
        draft.editReason = .tone
        draft.ackHardBlocks = true
        let nextOccurrenceJSON = """
        {
          "id": "ix_vg_1",
          "machine_id": "m1",
          "session_id": "s1",
          "kind": "permission",
          "created_at": "2026-12-09T12:00:00Z",
          "tool_name": "message_send",
          "editable_text": "\(original.replacingOccurrences(of: "\n", with: "\\n"))",
          "draft_sha256": "\(originalSHA)",
          "lint_report": {
            "lang": "zh",
            "hard_blocks": [{ "code": "NEW_NUMBER", "msg": "Unverified number" }]
          }
        }
        """
        if let nextOcc = try? JSON.decoder.decode(Interaction.self, from: Data(nextOccurrenceJSON.utf8)) {
            draft.sync(with: nextOcc)
            #expect(!draft.ackHardBlocks)
            #expect(!draft.textChanged)
            #expect(draft.editReason == nil)
        } else {
            Issue.record("failed to decode next occurrence fixture")
        }

        // Card with draft_sha256 only (no editable_text) falls back to draft_sha256 on plain allow.
        let hashOnlyIX = Interaction(
            id: "ix_hash_only",
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            toolName: "message_send",
            lintReport: VoiceLintReport(lang: .en, softHints: [VoiceLintSoftHint(code: .ENDASH, msg: "Avoid em-dash")]),
            draftSHA256: "fedcba98"
        )
        let hashOnlyDraft = PermissionApprovalDraft(interaction: hashOnlyIX)
        #expect(hashOnlyDraft.canAllow)
        #expect(hashOnlyDraft.offersAlways(for: hashOnlyIX, baseOffersAlways: hashOnlyIX.offersAlways))
        #expect(hashOnlyDraft.allowResolution(for: hashOnlyIX)?.approvedTextSHA256 == "fedcba98")
        #expect(hashOnlyDraft.allowResolution(always: true, for: hashOnlyIX, baseOffersAlways: hashOnlyIX.offersAlways)?.approvedTextSHA256 == nil)
    }

    // MARK: Outward send cards: the second confirmation after `reconfirm_after`

    /// An outward send card drafted `minutes` before `now`; the hub sets `reconfirm_after` to its drafting plus 30 minutes.
    private func sendCard(_ id: String, draftedMinutesAgo minutes: Double, now: Date = Date(),
                          editableText: String? = nil, lintReport: VoiceLintReport? = nil) -> Interaction {
        let drafted = now.addingTimeInterval(-minutes * 60)
        return Interaction(
            id: id,
            machineID: "m1",
            sessionID: "s1",
            kind: .permission,
            createdAt: drafted,
            reconfirmAfter: drafted.addingTimeInterval(30 * 60),
            toolName: "message_send",
            editableText: editableText,
            lintReport: lintReport
        )
    }

    @Test func interactionReconfirmAfterDecodesEncodesAndTurnsOnAtItsMoment() throws {
        let json = """
        {
          "id": "ix_send_1",
          "machine_id": "m1",
          "session_id": "s1",
          "kind": "permission",
          "tool_name": "message_send",
          "created_at": "2026-12-30T08:00:00Z",
          "reconfirm_after": "2026-12-30T08:30:00Z"
        }
        """
        let decoded = try JSON.decoder.decode(Interaction.self, from: Data(json.utf8))
        let moment = try #require(decoded.reconfirmAfter)
        #expect(moment == JSON.parseDate("2026-12-30T08:30:00Z"))
        #expect(decoded.hasSendReconfirm)
        // The card form shows the drafted time from the start; the second confirmation starts at the moment itself.
        #expect(decoded.usesOutboundPermissionForm)
        #expect(!decoded.needsSendReconfirm(at: moment.addingTimeInterval(-1)))
        #expect(decoded.needsSendReconfirm(at: moment))
        #expect(decoded.needsSendReconfirm(at: moment.addingTimeInterval(3600)))

        let reencoded = try JSON.encoder.encode(decoded)
        let object = try #require(try JSONSerialization.jsonObject(with: reencoded) as? [String: Any])
        #expect(object["reconfirm_after"] as? String == "2026-12-30T08:30:00Z")
        #expect(try JSON.decoder.decode(Interaction.self, from: reencoded).reconfirmAfter == moment)

        // Every other card carries none.
        let plain = Interaction(id: "ix_plain", machineID: "m1", sessionID: "s1", kind: .permission, toolName: "Bash")
        #expect(!plain.hasSendReconfirm)
        #expect(!plain.needsSendReconfirm(at: .distantFuture))
        #expect(!plain.usesOutboundPermissionForm)
        let plainObject = try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(plain)) as? [String: Any])
        #expect(plainObject["reconfirm_after"] == nil)
        // One that does not read as a time never takes the card with it, and asks for the second confirmation at once.
        let malformed = """
        {"id": "ix_send_2", "machine_id": "m1", "session_id": "s1", "kind": "permission", "reconfirm_after": 12}
        """
        let unreadable = try JSON.decoder.decode(Interaction.self, from: Data(malformed.utf8))
        #expect(unreadable.hasSendReconfirm)
        #expect(unreadable.needsSendReconfirm(at: Date()))
        let absent = """
        {"id": "ix_send_3", "machine_id": "m1", "session_id": "s1", "kind": "permission", "reconfirm_after": null}
        """
        #expect(try JSON.decoder.decode(Interaction.self, from: Data(absent.utf8)).reconfirmAfter == nil)
    }

    @Test func resolutionEncodesAckStaleOnlyWhenTrueAndOnlyOnAllow() throws {
        func wire(_ r: Resolution) throws -> [String: Any] {
            try #require(try JSONSerialization.jsonObject(with: JSON.encoder.encode(r)) as? [String: Any])
        }
        let allow = try wire(Resolution.permissionAllow(selectedSender: "larkcli:bot", ackHardBlocks: true, ackStale: true))
        #expect(allow["allow"] as? Bool == true)
        #expect(allow["ack_stale"] as? Bool == true)
        #expect(allow["ack_hard_blocks"] as? Bool == true)
        #expect(allow["selected_sender"] as? String == "larkcli:bot")

        // The hub asks it of every Allow of a late send card, Always included.
        let always = try wire(Resolution.permissionAllow(always: true, ackStale: true))
        #expect(always["always"] as? Bool == true)
        #expect(always["ack_stale"] as? Bool == true)

        // Absent unless true.
        #expect(try wire(Resolution(allow: true))["ack_stale"] == nil)
        #expect(try wire(Resolution.permissionAllow())["ack_stale"] == nil)
        #expect(try wire(Resolution.permissionAllow(ackStale: false))["ack_stale"] == nil)
        #expect(try wire(Resolution(allow: true, ackStale: false))["ack_stale"] == nil)

        // Even constructed directly with the flag, deny, dismiss and cancel never carry it.
        let deny = try wire(Resolution(allow: false, message: "Not now", ackStale: true))
        #expect(deny["allow"] as? Bool == false)
        #expect(deny["ack_stale"] == nil)
        #expect(try wire(Resolution(dismiss: true, ackStale: true))["ack_stale"] == nil)
        #expect(try wire(Resolution(cancel: true, ackStale: true))["ack_stale"] == nil)
        #expect(try wire(Resolution(allow: true, dismiss: true, ackStale: true))["ack_stale"] == nil)
        #expect(try wire(Resolution(allow: true, cancel: true, ackStale: true))["ack_stale"] == nil)
        #expect(try wire(Resolution(approve: true, mode: "acceptEdits", ackStale: true))["ack_stale"] == nil)
        #expect(try wire(Resolution.permissionDeny(message: "Wait"))["ack_stale"] == nil)

        let decoded = try JSON.decoder.decode(Resolution.self, from: Data(#"{"allow":true,"ack_stale":true}"#.utf8))
        #expect(decoded.ackStale == true)
    }

    @Test func permissionApprovalDraftAsksAgainBeforeAllowingALateSendCard() {
        let now = Date()
        let fresh = sendCard("ix_send_fresh", draftedMinutesAgo: 5, now: now, editableText: "Draft")
        let stale = sendCard("ix_send_stale", draftedMinutesAgo: 45, now: now, editableText: "Draft")

        // Inside the window: one step, and nothing about staleness on the wire.
        let freshDraft = PermissionApprovalDraft(interaction: fresh)
        #expect(!freshDraft.needsStaleConfirmation(for: fresh, at: now))
        let freshAllow = freshDraft.allowResolution(for: fresh, now: now)
        #expect(freshAllow?.allow == true)
        #expect(freshAllow?.ackStale == nil)

        // The same card, read after its moment: staleness turns on with the time, not with a value kept from before.
        let moment = now.addingTimeInterval(26 * 60)
        #expect(freshDraft.needsStaleConfirmation(for: fresh, at: moment))
        #expect(freshDraft.allowResolution(for: fresh, now: moment) == nil)

        // Past it: Allow stays tappable, but no Allow is built until the owner confirms again; Deny is never held.
        var draft = PermissionApprovalDraft(interaction: stale)
        #expect(draft.canAllow)
        #expect(draft.needsStaleConfirmation(for: stale, at: now))
        #expect(draft.allowResolution(for: stale, now: now) == nil)
        #expect(draft.allowResolution(always: true, for: stale, baseOffersAlways: true, now: now) == nil)
        #expect(draft.denyResolution() == Resolution.permissionDeny())
        #expect(draft.denyResolution().ackStale == nil)

        draft.ackStale = true
        #expect(!draft.needsStaleConfirmation(for: stale, at: now))
        let confirmed = draft.allowResolution(for: stale, now: now)
        #expect(confirmed?.allow == true)
        #expect(confirmed?.ackStale == true)
        #expect(confirmed?.editedText == nil)
        let confirmedAlways = draft.allowResolution(always: true, for: stale, baseOffersAlways: true, now: now)
        #expect(confirmedAlways?.always == true)
        #expect(confirmedAlways?.ackStale == true)
        #expect(draft.denyResolution().ackStale == nil)

        // Reset where the hard-block acknowledgement is: an edit, then the edited text goes with the next confirmation.
        draft.editedText = "Revised"
        #expect(!draft.ackStale)
        #expect(draft.allowResolution(for: stale, now: now) == nil)
        draft.ackStale = true
        let edited = draft.allowResolution(for: stale, now: now)
        #expect(edited?.editedText == "Revised")
        #expect(edited?.ackStale == true)

        // A new occurrence of the card starts over.
        var replaced = stale
        replaced.id = "ix_send_stale_2"
        draft.sync(with: replaced)
        #expect(!draft.ackStale)
        #expect(draft.needsStaleConfirmation(for: replaced, at: now))

        // With blocking voice-lint findings both acknowledgements are needed, and both go on the wire.
        let hardBlock = VoiceLintHardBlock(code: .NEWNUMBER, msg: "Unverified number", sourceClause: "10", outClause: "20")
        let blocked = sendCard("ix_send_blocked", draftedMinutesAgo: 45, now: now, editableText: "Draft",
                               lintReport: VoiceLintReport(lang: .en, hardBlocks: [hardBlock]))
        var blockedDraft = PermissionApprovalDraft(interaction: blocked)
        #expect(!blockedDraft.canAllow)
        blockedDraft.ackStale = true
        #expect(blockedDraft.allowResolution(for: blocked, now: now) == nil)
        blockedDraft.ackHardBlocks = true
        let both = blockedDraft.allowResolution(for: blocked, now: now)
        #expect(both?.ackHardBlocks == true)
        #expect(both?.ackStale == true)
        // A changed lint report takes both back.
        var relinted = blocked
        relinted.lintReport = VoiceLintReport(lang: .en, hardBlocks: [hardBlock, hardBlock])
        blockedDraft.sync(with: relinted)
        #expect(!blockedDraft.ackHardBlocks)
        #expect(!blockedDraft.ackStale)
    }

    @Test func oneTapPathsRefuseALateSendCardAndTakeAFreshOne() {
        let folder = FileManager.default.temporaryDirectory.appending(path: "send-reconfirm-quick-" + UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: folder) }
        // No sender choice, editable text or lint findings: only the time decides.
        let fresh = sendCard("ix_send_fresh", draftedMinutesAgo: 5)
        let stale = sendCard("ix_send_stale", draftedMinutesAgo: 45)

        #expect(!fresh.requiresInteractiveApproval)
        #expect(!fresh.requiresInput)
        #expect(fresh.usesOutboundPermissionForm)
        #expect(ApproveFirstIntent.resolution(for: fresh) == Resolution(allow: true))
        #expect(NotificationActions.answerable(fresh.id, action: NotificationActions.allow, among: [fresh]))
        #expect(NotificationActions.answerable(fresh.id, action: NotificationActions.deny, among: [fresh]))

        #expect(stale.requiresInteractiveApproval)
        #expect(stale.requiresInput)
        #expect(!stale.requiresFieldInput)
        #expect(stale.usesOutboundPermissionForm)
        // Siri / Action button, the notification's and the Live Activity's Allow: refused, read when pressed.
        #expect(ApproveFirstIntent.resolution(for: stale) == nil)
        #expect(!NotificationActions.answerable(stale.id, action: NotificationActions.allow, among: [fresh, stale]))
        // Deny is never held back.
        #expect(NotificationActions.answerable(stale.id, action: NotificationActions.deny, among: [fresh, stale]))
        // What the bare buttons send never carries the confirmation.
        #expect(NotificationActions.resolution(action: NotificationActions.allow)?.ackStale == nil)
        #expect(FleetActions.resolution(.allow).ackStale == nil)
        #expect(FleetActions.resolution(.deny).ackStale == nil)

        // The watch gets the moment with the card, and reads it against its own clock at the tap.
        let model = AppModel(stateFolder: folder, readHubRegistry: { .registry(HubRegistry()) })
        model.replaceInteractions("", [fresh, stale])
        let watchCards = model.watchSummary().interactions
        #expect(watchCards.first { $0.id == stale.id }?.requiresInput == true)
        #expect(watchCards.first { $0.id == stale.id }?.needsSendReconfirm() == true)
        #expect(watchCards.first { $0.id == fresh.id }?.requiresInput == false)
        #expect(watchCards.first { $0.id == fresh.id }?.reconfirmAfter == fresh.reconfirmAfter)
    }

    @Test func sendReconfirmRefusalIsSaidInPlainWords() {
        let refused = APIError(status: 409, message: "second confirmation required", fields: ["code": "send_reconfirm_required"])
        let text = OutboundSenderError.localizedMessage(for: refused)
        #expect(text == String(localized: "This was drafted more than 30 minutes ago. Open Persona to check it and confirm before sending."))
        #expect(refused.businessMessage == text)
        #expect(IntentFailure.sentence(for: refused) == text)
        // The senders did not change: nothing to reload, and the card stays answerable.
        #expect(!OutboundSenderError.isSenderInvalidationError(refused))
        #expect(OutboundSenderError.localizedMessage(for: OutboundSenderError.needsSendReconfirm) == text)
    }

    @Test func voiceLintCopyUsesAccurateNonInvertedLabels() {
        #expect(VoiceLintCopy.autoFixLabel(.cjkLatinSpace) == String(localized: "Removed extra spacing between Chinese and Latin text"))
        #expect(VoiceLintCopy.autoFixLabel(.trailingPeriod) == String(localized: "Trimmed trailing period on a short reply"))
        #expect(VoiceLintCopy.autoFixLabel(.unknown("future_fix")) == "future_fix")

        #expect(VoiceLintCopy.editReasonLabel(.tooLong) == String(localized: "Too long"))
        #expect(VoiceLintCopy.editReasonLabel(.tone) == String(localized: "Tone"))
        #expect(VoiceLintCopy.editReasonLabel(.factError) == String(localized: "Fact error"))
        #expect(VoiceLintCopy.editReasonLabel(.overstepped) == String(localized: "Overstepped"))
        #expect(VoiceLintCopy.editReasonLabel(.other) == String(localized: "Other [Voice Lint]"))
        #expect(VoiceLintCopy.editReasonLabel(.unknown("future_reason")) == "future_reason")
    }
}
