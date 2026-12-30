package persona.feature.chat

import android.content.Context
import androidx.test.core.app.ApplicationProvider
import androidx.test.ext.junit.runners.AndroidJUnit4
import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import org.junit.runner.RunWith
import org.robolectric.annotation.Config
import kotlinx.serialization.json.JsonArray
import kotlinx.serialization.json.JsonNull
import kotlinx.serialization.json.JsonObject
import kotlinx.serialization.json.JsonPrimitive
import kotlinx.serialization.json.buildJsonObject
import kotlinx.serialization.json.jsonObject
import kotlinx.serialization.json.put
import persona.core.contracts.Interaction
import persona.core.contracts.JsonCodec
import persona.core.contracts.Resolution
import persona.core.contracts.SenderOption
import persona.core.contracts.Session
import persona.core.contracts.generated.VoiceLintEditReason
import persona.core.contracts.generated.VoiceLintHardBlock
import persona.core.contracts.generated.VoiceLintHardBlockCode
import persona.core.contracts.generated.VoiceLintLang
import persona.core.contracts.generated.VoiceLintReport
import persona.core.contracts.generated.VoiceLintSoftHint
import persona.core.contracts.generated.VoiceLintSoftHintCode
import persona.core.domain.answer.AnswerDraft
import persona.core.domain.answer.OutboundDraftHash
import persona.core.hub.HubError
import persona.core.hub.HubFailure

@RunWith(AndroidJUnit4::class)
@Config(sdk = [35])
class PermissionSenderAndReceiptTest {
    private val res get() = ApplicationProvider.getApplicationContext<Context>().resources

    private val botOption = SenderOption(key = "bot:1", label = "Assistant Bot", connector = "larkcli", identity = "bot")
    private val userOption = SenderOption(key = "user:1", label = "Personal Account", connector = "lark", identity = "user")
    private val senderPermission = Interaction(
        id = "ix-sender",
        machineId = "m1",
        sessionId = "s1",
        kind = "permission",
        toolName = "lark_send",
        summary = "Send message to Group A",
        senderOptions = listOf(botOption, userOption),
        defaultSender = "bot:1",
        editableText = "Original message",
    )

    @Config(qualifiers = "en")
    @Test
    fun answeredTextAndReceiptEchoSelectedSenderEditedStateAndDenyReasonInEnglish() {
        assertEquals(
            "Allowed · Personal Account",
            AnsweredText.summary(res, senderPermission, Resolution(allow = true, selectedSender = "user:1")),
        )
        assertEquals(
            "Allowed (edited) · Assistant Bot",
            AnsweredText.summary(res, senderPermission, Resolution(allow = true, selectedSender = "bot:1", editedText = "Edited body")),
        )
        assertEquals(
            "Denied: wrong chat",
            AnsweredText.summary(res, senderPermission, Resolution(allow = false, message = "wrong chat")),
        )
        val receipt = AnswerReceipt(
            senderPermission,
            Resolution(allow = true, selectedSender = "user:1", editedText = "Edited body"),
        ).text(res)!!
        assertTrue(receipt.contains("Allowed (edited)"))
        assertTrue(receipt.contains("Personal Account"))
    }

    @Config(qualifiers = "zh")
    @Test
    fun answeredTextAndFriendly400RefusalLocalizeInChinese() {
        assertEquals(
            "允许（已编辑） · Personal Account",
            AnsweredText.summary(res, senderPermission, Resolution(allow = true, selectedSender = "user:1", editedText = "修改后")),
        )
        val sender400 = classifyInteractionFailure(
            HubFailure(HubError.Server, "selected_sender is invalid or unavailable for this card", status = 400),
        )
        assertEquals(InteractionSubmission.Refused, sender400.submission)
        val senderNotice = sender400.notice(res, senderPermission)
        assertFalse("Must never leak raw English hub error", senderNotice.contains("selected_sender"))
        assertTrue(senderNotice.contains("发送身份"))

        val edited400 = classifyInteractionFailure(
            HubFailure(HubError.Server, "edited_text requires an editable permission card and a plain allow", status = 400),
        )
        assertEquals(InteractionSubmission.Refused, edited400.submission)
        val editedNotice = edited400.notice(res, senderPermission)
        assertFalse("Must never leak raw English hub error", editedNotice.contains("edited_text"))
        assertTrue(editedNotice.contains("正文"))
    }

    @Config(qualifiers = "en")
    @Test
    fun trayApprovalRejectsSenderOptionPermissionCard() {
        val liveSession = Session(machineId = "m1", sessionId = "s1", status = "blocked")
        assertNull("Sender-option cards must never allow blind 1-tap tray approval", trayApproval(senderPermission, liveSession))
    }

    @Test
    fun requestDraftJournalRoundTripsSelectedSenderAndEditedText() {
        val store = mutableMapOf<String, String>()
        val journal = RequestDraftJournal(read = store::get, write = { k, v -> if (v == null) store.remove(k) else store[k] = v })
        val saved = AnswerDraft(
            message = "",
            selectedSender = "user:1",
            editedText = "Revised copy",
            ackHardBlocks = true,
            editReason = VoiceLintEditReason.Tone,
        )
        journal.save("hub/gen", senderPermission, saved)
        val loaded = journal.load("hub/gen", senderPermission)
        assertEquals("user:1", loaded.selectedSender)
        assertEquals("Revised copy", loaded.editedText)
        assertEquals(VoiceLintEditReason.Tone, loaded.editReason)
        assertFalse("ackHardBlocks must never persist across journal loads", loaded.ackHardBlocks)
    }

    @Config(qualifiers = "zh")
    @Test
    fun voiceGateRefusalsIncludingHttp409LocalizeWithoutLeakingCodes() {
        val ack400 = classifyInteractionFailure(
            HubFailure(HubError.Server, "voice_lint_ack_required", status = 400, code = "voice_lint_ack_required"),
        )
        assertEquals(InteractionSubmission.Refused, ack400.submission)
        assertEquals("voice_lint_ack_required", ack400.code)
        val ackNotice = ack400.notice(res, senderPermission)
        assertFalse(ackNotice.contains("voice_lint_ack_required"))
        assertTrue(ackNotice.contains("勾选确认"))

        val mismatch409 = classifyInteractionFailure(
            HubFailure(HubError.Server, "HTTP 409", status = 409, code = "approved_text_mismatch"),
        )
        assertEquals(InteractionSubmission.Refused, mismatch409.submission)
        assertEquals(409, mismatch409.status)
        assertEquals("approved_text_mismatch", mismatch409.code)
        val mismatchNotice = mismatch409.notice(res, senderPermission)
        assertFalse(mismatchNotice.contains("approved_text_mismatch"))
        assertTrue(mismatchNotice.contains("最新草稿"))

        val reason400 = classifyInteractionFailure(
            HubFailure(HubError.Server, "invalid_edit_reason", status = 400, code = "invalid_edit_reason"),
        )
        assertEquals(InteractionSubmission.Refused, reason400.submission)
        val reasonNotice = reason400.notice(res, senderPermission)
        assertFalse(reasonNotice.contains("invalid_edit_reason"))
        assertTrue(reasonNotice.contains("所选原因"))
    }

    @Config(qualifiers = "en")
    @Test
    fun trayApprovalBlocksHardBlocksButAllowsSoftHintsOnlyWithHash() {
        val liveSession = Session(machineId = "m1", sessionId = "s1", status = "blocked")
        val hardCard = Interaction(
            id = "ix-hard-tray",
            machineId = "m1",
            sessionId = "s1",
            kind = "permission",
            toolName = "lark_send",
            editableText = "Ship 🚀🎉 now",
            lintReport = VoiceLintReport(
                lang = VoiceLintLang.En,
                hardBlocks = listOf(VoiceLintHardBlock(code = VoiceLintHardBlockCode.NEWSTATUS, msg = "New status")),
            ),
        )
        assertNull("Hard-block card must not allow 1-tap tray approval", trayApproval(hardCard, liveSession))

        val softCard = hardCard.copy(
            id = "ix-soft-tray",
            // Non-outward (no editable_text): soft hints alone keep one-tap tray approval; editable outward text never does.
            editableText = null,
            lintReport = VoiceLintReport(
                lang = VoiceLintLang.En,
                softHints = listOf(VoiceLintSoftHint(code = VoiceLintSoftHintCode.EMOJI, msg = "Avoid emoji")),
            ),
            draftSha256 = OutboundDraftHash.sha256Hex("Ship 🚀🎉 now"),
        )
        val resolution = trayApproval(softCard, liveSession)
        assertEquals(true, resolution?.allow)
        assertEquals(
            "a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d",
            resolution?.approvedTextSha256,
        )
    }

    @Test
    fun requestDraftJournalIgnoresCorruptAndUnknownEditReasonValues() {
        val store = mutableMapOf<String, String>()
        val journal = RequestDraftJournal(read = store::get, write = { k, v -> if (v == null) store.remove(k) else store[k] = v })
        journal.save(
            "hub/gen",
            senderPermission,
            AnswerDraft(
                selectedSender = "user:1",
                editedText = "Revised copy",
                ackHardBlocks = true,
                editReason = VoiceLintEditReason.Tone,
            ),
        )
        val storedKey = store.keys.single()
        val storedObj = JsonCodec.parseToJsonElement(store.getValue(storedKey)).jsonObject
        val baseDraft = storedObj.getValue("draft").jsonObject

        for (badReason in listOf(
            JsonPrimitive("future_reason"),
            JsonPrimitive(123),
            JsonPrimitive(true),
            JsonNull,
            JsonArray(listOf(JsonPrimitive("tone"))),
        )) {
            val corruptedDraft = JsonObject(baseDraft + ("editReason" to badReason))
            store[storedKey] = JsonObject(storedObj + ("draft" to corruptedDraft)).toString()
            val loaded = journal.load("hub/gen", senderPermission)
            assertNull("Corrupt editReason=$badReason must decode safely to null", loaded.editReason)
            assertEquals("user:1", loaded.selectedSender)
            assertEquals("Revised copy", loaded.editedText)
            assertFalse(loaded.ackHardBlocks)
        }
    }

    @Test
    fun requestEditorOutboundPreservationAndTransientResetMatrix() {
        val plainPermission = Interaction(id = "ix-plain", machineId = "m1", sessionId = "s1", kind = "permission", toolName = "Bash")
        assertFalse(plainPermission.preservesOutboundDraftOnSubmit())
        assertTrue(senderPermission.preservesOutboundDraftOnSubmit())
        assertTrue(plainPermission.copy(editableText = "Draft").preservesOutboundDraftOnSubmit())
        assertTrue(plainPermission.copy(draftSha256 = OutboundDraftHash.sha256Hex("Draft")).preservesOutboundDraftOnSubmit())
        assertTrue(
            plainPermission.copy(
                lintReport = VoiceLintReport(
                    lang = VoiceLintLang.En,
                    hardBlocks = listOf(VoiceLintHardBlock(code = VoiceLintHardBlockCode.NEWSTATUS, msg = "New status")),
                ),
            ).preservesOutboundDraftOnSubmit(),
        )
        assertFalse(
            "Secret cards must never keep draft state on submit",
            senderPermission.copy(secret = true).preservesOutboundDraftOnSubmit(),
        )

        val before = AnswerDraft(
            message = "Need tweak",
            selectedSender = "user:1",
            editedText = "Edited body",
            ackHardBlocks = true,
            editReason = VoiceLintEditReason.FactError,
            password = "secret-password",
            values = mapOf("input" to "sensitive"),
            fields = buildJsonObject { put("token", "secret") },
            openedElicitationUrl = "https://example.com/auth",
        )
        val after = before.resetTransientForOutboundRetry()
        assertEquals("Need tweak", after.message)
        assertEquals("user:1", after.selectedSender)
        assertEquals("Edited body", after.editedText)
        assertEquals(VoiceLintEditReason.FactError, after.editReason)
        assertFalse("ackHardBlocks must reset on submit/refusal", after.ackHardBlocks)
        assertEquals("", after.password)
        assertTrue(after.values.isEmpty())
        assertTrue(after.fields.isEmpty())
        assertNull(after.openedElicitationUrl)
    }

    /** A send card drafted at 09:00; the hub stamps `reconfirm_after` 30 minutes later. */
    private val sendCard = Interaction(
        id = "ix-send",
        machineId = "m1",
        sessionId = "s1",
        kind = "permission",
        toolName = "message_send",
        summary = "Send message to Group A",
        outwardWrite = true,
        createdAt = "2026-12-30T09:00:00Z",
        reconfirmAfter = "2026-12-30T09:30:00Z",
    )

    @Config(qualifiers = "en")
    @Test
    fun trayApprovalRefusesAStaleSendCardButAllowsAFreshOne() {
        val liveSession = Session(machineId = "m1", sessionId = "s1", status = "blocked")
        // Under U1-V2, outward_write cards never allow 1-tap tray approval even while fresh.
        assertNull(trayApproval(sendCard, liveSession, java.time.Instant.parse("2026-12-30T09:10:00Z")))
        assertNull(trayApproval(sendCard, liveSession, java.time.Instant.parse("2026-12-30T09:30:00Z")))

        // Independently verify reconfirm_after alone gates trayApproval when a card transitions from fresh to stale.
        val reconfirmOnly = sendCard.copy(outwardWrite = null)
        val fresh = trayApproval(reconfirmOnly, liveSession, java.time.Instant.parse("2026-12-30T09:10:00Z"))
        assertEquals(true, fresh?.allow)
        assertNull(fresh?.ackStale)
        assertNull(
            "A send card past its reconfirmation moment must never be 1-tap approved from the tray",
            trayApproval(reconfirmOnly, liveSession, java.time.Instant.parse("2026-12-30T09:30:00Z")),
        )
        assertNull(trayApproval(reconfirmOnly, liveSession, java.time.Instant.parse("2026-12-30T15:00:00Z")))
        // The current time decides by default: this card's moment is long past.
        assertNull(trayApproval(reconfirmOnly.copy(createdAt = "2020-01-01T00:00:00Z", reconfirmAfter = "2020-01-01T00:30:00Z"), liveSession))
    }

    @Config(qualifiers = "zh")
    @Test
    fun sendReconfirmRefusalLocalizesKeepsItsCodeAndLeavesTheCardAnswerable() {
        val refused = classifyInteractionFailure(
            HubFailure(HubError.Server, "HTTP 409", status = 409, code = "send_reconfirm_required"),
        )
        assertEquals(InteractionSubmission.Refused, refused.submission)
        assertEquals(409, refused.status)
        assertEquals("send_reconfirm_required", refused.code)
        assertFalse("A refused card stays on the page", refused.withdraw)
        assertEquals(persona.core.domain.CardAnswer.Refused, refused.card)
        val notice = refused.notice(res, sendCard)
        assertFalse(notice.contains("send_reconfirm_required"))
        assertTrue(notice.contains("再次确认发送"))
    }

    @Config(qualifiers = "zh")
    @Test
    fun sendDraftedTextSaysTheClockTimeAndHowLongAgo() {
        val zone = java.time.ZoneId.of("UTC")
        val drafted = java.time.Instant.parse("2026-12-30T09:00:00Z")
        val soon = java.time.Instant.parse("2026-12-30T09:45:00Z")
        val recent = sendDraftedText(drafted, soon, res, zone)
        assertTrue(recent, recent.startsWith("起草于"))
        assertTrue(recent, recent.contains(relativeTime(drafted, soon, res, zone)))
        assertTrue(recent, recent.contains("45 分钟前"))
        // A card older than a day says its date instead of "N hours ago".
        val old = sendDraftedText(drafted, java.time.Instant.parse("2027-01-02T09:00:00Z"), res, zone)
        assertEquals(
            res.getString(
                R.string.chat_send_drafted,
                persona.core.designsystem.LocalizedFormats.format(
                    drafted, persona.core.designsystem.LocalizedFormats.MONTH_DAY_TIME, res.configuration.locales[0], zone),
            ),
            old,
        )
        assertTrue(old, old.startsWith("起草于"))
    }

    @Test
    fun staleSendConfirmationNeverEntersSavedDraftsAndResetsOnRetry() {
        assertTrue("A send card keeps its draft through a 409 refusal", sendCard.preservesOutboundDraftOnSubmit())
        val confirmed = AnswerDraft(message = "Need tweak", ackStale = true)
        assertFalse("ackStale must never enter a saved draft", confirmed.forStorage(sendCard).ackStale)
        assertEquals("Need tweak", confirmed.forStorage(sendCard).message)
        val retry = confirmed.resetTransientForOutboundRetry()
        assertFalse("ackStale must reset on submit/refusal", retry.ackStale)
        assertEquals("Need tweak", retry.message)
    }
}
