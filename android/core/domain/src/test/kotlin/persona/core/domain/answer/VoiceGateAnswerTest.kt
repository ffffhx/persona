package persona.core.domain.answer

import org.junit.Assert.assertEquals
import org.junit.Assert.assertFalse
import org.junit.Assert.assertNull
import org.junit.Assert.assertTrue
import org.junit.Test
import java.time.Instant
import persona.core.contracts.Interaction
import persona.core.contracts.generated.VoiceAutoFixCode
import persona.core.contracts.generated.VoiceLintEditReason
import persona.core.contracts.generated.VoiceLintHardBlock
import persona.core.contracts.generated.VoiceLintHardBlockCode
import persona.core.contracts.generated.VoiceLintLang
import persona.core.contracts.generated.VoiceLintReport
import persona.core.contracts.generated.VoiceLintSoftHint
import persona.core.contracts.generated.VoiceLintSoftHintCode

class VoiceGateAnswerTest {
    private val hardBlockReport = VoiceLintReport(
        lang = VoiceLintLang.Zh,
        hardBlocks = listOf(
            VoiceLintHardBlock(
                code = VoiceLintHardBlockCode.NEWNUMBER,
                msg = "草稿新增了原意中未出现的数字 500",
                sourceClause = "预算待确认",
                outClause = "预算 500 万",
            ),
        ),
        softHints = listOf(
            VoiceLintSoftHint(code = VoiceLintSoftHintCode.EMOJI, msg = "建议去掉表情符号"),
        ),
        autoFixes = listOf(VoiceAutoFixCode.CjkLatinSpace),
    )

    private val softHintsOnlyReport = VoiceLintReport(
        lang = VoiceLintLang.En,
        softHints = listOf(
            VoiceLintSoftHint(code = VoiceLintSoftHintCode.ENMSGFILLER, msg = "Trim filler"),
        ),
        autoFixes = listOf(VoiceAutoFixCode.TrailingPeriod),
    )

    private fun voiceCard(
        editableText: String? = "第一行\r\n第二行",
        lintReport: VoiceLintReport? = hardBlockReport,
        draftSha256: String? = editableText?.let(OutboundDraftHash::sha256Hex),
        alwaysHonored: Boolean? = true,
        alwaysLabel: String? = "Always allow",
        ownerProposal: Boolean? = null,
        approvalBatchId: String? = null,
        phrases: List<String>? = null,
    ) = Interaction(
        id = "ix-voice-1",
        machineId = "m1",
        sessionId = "s1",
        kind = "permission",
        toolName = "lark_send",
        editableText = editableText,
        lintReport = lintReport,
        draftSha256 = draftSha256,
        alwaysHonored = alwaysHonored,
        alwaysLabel = alwaysLabel,
        ownerProposal = ownerProposal,
        approvalBatchId = approvalBatchId,
        ownerApprovalPhrases = phrases,
    )

    @Test
    fun canonicalSha256MatchesAllFourCrossPlatformVectors() {
        assertEquals(
            "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855",
            OutboundDraftHash.sha256Hex(""),
        )
        assertEquals(
            "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
            OutboundDraftHash.sha256Hex("abc"),
        )
        val expectedMultiline = "61f8655a9b219b9ce122c6c7cd59ad09feac38240699cfec8d0c9b1e81a748ab"
        assertEquals(expectedMultiline, OutboundDraftHash.sha256Hex("第一行\r\n第二行"))
        assertEquals(expectedMultiline, OutboundDraftHash.sha256Hex("第一行\r第二行"))
        assertEquals(expectedMultiline, OutboundDraftHash.sha256Hex("第一行\n第二行"))
        assertEquals(
            "a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d",
            OutboundDraftHash.sha256Hex("Ship 🚀🎉 now"),
        )

        assertFalse(OutboundDraftHash.isTextChanged("第一行\r\n第二行", "第一行\n第二行"))
        assertFalse(OutboundDraftHash.isTextChanged("第一行\n第二行", "第一行\r第二行"))
        assertTrue(OutboundDraftHash.isTextChanged("第一行\r\n第二行", "第一行\n第三行"))
    }

    @Test
    fun presentationGuardsBlockHardBlocksButKeepSoftHintsQuickApprovable() {
        val hardCard = voiceCard(editableText = null, lintReport = hardBlockReport)
        assertTrue(hardCard.hasVoiceLintHardBlocks)
        assertTrue(hardCard.hasVoiceLintDiagnostics)
        assertTrue(hardCard.hasVoiceGateMetadata)
        assertFalse(hardCard.offersAlways)
        assertTrue(hardCard.blocksQuickAllow)

        val softCard = voiceCard(editableText = null, lintReport = softHintsOnlyReport)
        assertFalse(softCard.hasVoiceLintHardBlocks)
        assertTrue(softCard.hasVoiceLintDiagnostics)
        assertTrue(softCard.hasVoiceGateMetadata)
        assertTrue(softCard.offersAlways)
        assertFalse(softCard.blocksQuickAllow)

        // Non-blank editable_text is outward and always blocks quick Allow, even with soft hints only.
        val editableSoft = voiceCard(editableText = "Ship now", lintReport = softHintsOnlyReport)
        assertTrue(editableSoft.blocksQuickAllow)

        val emptyReportCard = voiceCard(editableText = null, lintReport = VoiceLintReport(lang = VoiceLintLang.En), draftSha256 = null)
        assertFalse(emptyReportCard.hasVoiceLintHardBlocks)
        assertFalse(emptyReportCard.hasVoiceLintDiagnostics)
        assertTrue(emptyReportCard.hasVoiceGateMetadata)
        assertFalse(emptyReportCard.blocksQuickAllow)
    }

    @Test
    fun hardBlocksBlockNonConversationQuickAllowAndOutwardEditableNeverQuickAllows() {
        val hardCard = voiceCard(lintReport = hardBlockReport)
        val editableSoftCard = voiceCard(editableText = "Ship \uD83D\uDE80\uD83C\uDF89 now", lintReport = softHintsOnlyReport)
        val nonOutwardSoftCard = voiceCard(editableText = null, lintReport = softHintsOnlyReport)
        for (entry in listOf(AnswerEntry.Notification, AnswerEntry.LockScreen, AnswerEntry.Watch, AnswerEntry.SiriShortcut)) {
            val blocked = AnswerBuilder.build(hardCard, AnswerAction.Allow, AnswerDraft(ackHardBlocks = true), AnswerContext(entry = entry))
            assertFalse("Entry $entry must block Allow on hard_blocks card", blocked.allowed)
            assertNull(blocked.resolution)

            // An editable outbound card never accepts one-tap Allow outside the conversation (U1-V2).
            val outwardBlocked = AnswerBuilder.build(editableSoftCard, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertFalse("Entry $entry must block Allow on editable outbound text", outwardBlocked.allowed)
            assertNull(outwardBlocked.resolution)

            // A non-outward soft-hints-only card keeps its existing quick Allow.
            val plainAllowed = AnswerBuilder.build(nonOutwardSoftCard, AnswerAction.Allow, AnswerDraft(), AnswerContext(entry = entry))
            assertTrue("Entry $entry should keep non-outward soft-hints card quick-approvable", plainAllowed.allowed)
            assertNull(plainAllowed.resolution?.ackHardBlocks)
        }
        val fullConversation = AnswerBuilder.build(editableSoftCard, AnswerAction.Allow, AnswerDraft(), AnswerContext())
        assertTrue(fullConversation.allowed)
        assertEquals(
            "a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d",
            fullConversation.resolution?.approvedTextSha256,
        )
        assertNull(fullConversation.resolution?.ackHardBlocks)
    }

    @Test
    fun alwaysAndOwnerReplyAreBlockedOnHardBlocksAckOrEditReason() {
        val hardProposal = voiceCard(
            lintReport = hardBlockReport,
            ownerProposal = true,
            approvalBatchId = "batch-1",
            phrases = listOf("发"),
        )
        assertFalse(AnswerBuilder.build(hardProposal, AnswerAction.Always, AnswerDraft()).allowed)
        assertFalse(AnswerBuilder.build(hardProposal, AnswerAction.Always, AnswerDraft(ackHardBlocks = true)).allowed)
        assertFalse(AnswerBuilder.build(hardProposal, AnswerAction.OwnerReply, AnswerDraft()).allowed)
        assertFalse(AnswerBuilder.build(hardProposal, AnswerAction.OwnerReply, AnswerDraft(ackHardBlocks = true)).allowed)

        val softProposal = voiceCard(
            lintReport = softHintsOnlyReport,
            ownerProposal = true,
            approvalBatchId = "batch-1",
            phrases = listOf("发"),
        )
        assertTrue(AnswerBuilder.build(softProposal, AnswerAction.OwnerReply, AnswerDraft()).allowed)
        assertFalse(AnswerBuilder.build(softProposal, AnswerAction.OwnerReply, AnswerDraft(ackHardBlocks = true)).allowed)
        assertFalse(AnswerBuilder.build(softProposal, AnswerAction.OwnerReply, AnswerDraft(editReason = VoiceLintEditReason.Tone)).allowed)

        val alwaysPlain = AnswerBuilder.build(softProposal, AnswerAction.Always, AnswerDraft())
        assertTrue(alwaysPlain.allowed)
        assertNull(alwaysPlain.resolution?.approvedTextSha256)
        assertNull(alwaysPlain.resolution?.ackHardBlocks)
        assertNull(alwaysPlain.resolution?.editReason)
        assertFalse(AnswerBuilder.build(softProposal, AnswerAction.Always, AnswerDraft(ackHardBlocks = true)).allowed)
        assertFalse(AnswerBuilder.build(softProposal, AnswerAction.Always, AnswerDraft(editReason = VoiceLintEditReason.TooLong)).allowed)
    }

    @Test
    fun allowEnforcesHardBlockAckCrlfRevertApprovedSha256AndEditReasonRules() {
        val card = voiceCard(editableText = "第一行\r\n第二行", lintReport = hardBlockReport)

        // Unedited & unacked hard_blocks -> blocked.
        assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft()).allowed)

        // CRLF-only change counts as unedited -> still blocked without ack, and blocks editReason!
        assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(editedText = "第一行\n第二行")).allowed)
        assertFalse(
            AnswerBuilder.build(
                card,
                AnswerAction.Allow,
                AnswerDraft(editedText = "第一行\n第二行", ackHardBlocks = true, editReason = VoiceLintEditReason.Tone),
            ).allowed,
        )

        // Unedited & acked -> allowed with ack_hard_blocks=true and canonical LF-normalized approved_text_sha256.
        val acked = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(editedText = "第一行\n第二行", ackHardBlocks = true))
        assertTrue(acked.allowed)
        assertEquals(true, acked.resolution?.allow)
        assertEquals(true, acked.resolution?.ackHardBlocks)
        assertNull(acked.resolution?.editedText)
        assertNull(acked.resolution?.editReason)
        assertEquals("61f8655a9b219b9ce122c6c7cd59ad09feac38240699cfec8d0c9b1e81a748ab", acked.resolution?.approvedTextSha256)

        // Edited non-blank text unlocks Allow without ack_hard_blocks, hashes edited text, and carries valid edit_reason.
        val edited = AnswerBuilder.build(
            card,
            AnswerAction.Allow,
            AnswerDraft(editedText = "Ship 🚀🎉 now", editReason = VoiceLintEditReason.FactError),
        )
        assertTrue(edited.allowed)
        assertEquals("Ship 🚀🎉 now", edited.resolution?.editedText)
        assertNull(edited.resolution?.ackHardBlocks)
        assertEquals("a7173d6f2f27a86bc92ace6e12ededf9407587403158f09a72c81ddfb7aa0c5d", edited.resolution?.approvedTextSha256)
        assertEquals(VoiceLintEditReason.FactError, edited.resolution?.editReason)

        // Unknown edit_reason is blocked even when edited.
        assertFalse(
            AnswerBuilder.build(
                card,
                AnswerAction.Allow,
                AnswerDraft(editedText = "Revised", editReason = VoiceLintEditReason.Unknown("bogus")),
            ).allowed,
        )

        // Card with draft_sha256 only (no editable_text) falls back to draft_sha256 on Allow.
        val hashOnly = voiceCard(editableText = null, lintReport = hardBlockReport, draftSha256 = "0123456789abcdef")
        val hashOnlyAllowed = AnswerBuilder.build(hashOnly, AnswerAction.Allow, AnswerDraft(ackHardBlocks = true))
        assertTrue(hashOnlyAllowed.allowed)
        assertEquals("0123456789abcdef", hashOnlyAllowed.resolution?.approvedTextSha256)
        assertEquals(true, hashOnlyAllowed.resolution?.ackHardBlocks)
    }

    @Test
    fun denyAndDismissWireSemanticsCarryOrStripVoiceGateFieldsCorrectly() {
        val card = voiceCard(editableText = "第一行\r\n第二行", lintReport = hardBlockReport)

        // Conversation Deny carries edit_reason and strips selected_sender, edited_text, ack_hard_blocks, approved_text_sha256.
        val convDeny = AnswerBuilder.build(
            card,
            AnswerAction.Deny,
            AnswerDraft(
                message = "Too risky",
                editedText = "Changed",
                ackHardBlocks = true,
                editReason = VoiceLintEditReason.Overstepped,
            ),
        )
        assertTrue(convDeny.allowed)
        val denyRes = convDeny.resolution!!
        assertEquals(false, denyRes.allow)
        assertEquals("Too risky", denyRes.message)
        assertEquals(VoiceLintEditReason.Overstepped, denyRes.editReason)
        assertNull(denyRes.ackHardBlocks)
        assertNull(denyRes.approvedTextSha256)
        assertNull(denyRes.editedText)
        assertNull(denyRes.selectedSender)

        // Non-Conversation Deny strips edit_reason too.
        val notifyDeny = AnswerBuilder.build(
            card,
            AnswerAction.Deny,
            AnswerDraft(message = "Skip", editReason = VoiceLintEditReason.TooLong, ackHardBlocks = true),
            AnswerContext(entry = AnswerEntry.Notification),
        )
        assertTrue(notifyDeny.allowed)
        assertNull(notifyDeny.resolution?.editReason)
        assertNull(notifyDeny.resolution?.ackHardBlocks)
        assertNull(notifyDeny.resolution?.approvedTextSha256)

        // Unknown edit_reason is rejected on Deny.
        assertFalse(
            AnswerBuilder.build(
                card,
                AnswerAction.Deny,
                AnswerDraft(editReason = VoiceLintEditReason.Unknown("invalid")),
            ).allowed,
        )

        // Dismiss strips all voice-gate fields.
        val dismiss = AnswerBuilder.build(
            card,
            AnswerAction.Dismiss,
            AnswerDraft(ackHardBlocks = true, editReason = VoiceLintEditReason.Other),
        )
        assertTrue(dismiss.allowed)
        assertEquals(true, dismiss.resolution?.dismiss)
        assertNull(dismiss.resolution?.ackHardBlocks)
        assertNull(dismiss.resolution?.approvedTextSha256)
        assertNull(dismiss.resolution?.editReason)
    }

    @Test
    fun voiceGateErrorMatchersMatchByCodeBeforeStatusIncludingHttp409() {
        assertTrue(OutboundSenderRules.isVoiceLintAckRequiredError(400, "voice_lint_ack_required", "msg"))
        assertTrue(OutboundSenderRules.isVoiceLintAckRequiredError(422, "voice_lint_ack_required", "msg"))
        assertTrue(OutboundSenderRules.isVoiceLintAckRequiredError(400, null, "voice_lint_ack_required"))

        // HTTP 409 approved_text_mismatch MUST match cleanly by code AND by 409 message fallback.
        assertTrue(OutboundSenderRules.isApprovedTextMismatchError(409, "approved_text_mismatch", "HTTP 409"))
        assertTrue(OutboundSenderRules.isApprovedTextMismatchError(400, "approved_text_mismatch", "msg"))
        assertTrue(OutboundSenderRules.isApprovedTextMismatchError(409, null, "approved_text_sha256 mismatch"))
        assertFalse(OutboundSenderRules.isApprovedTextMismatchError(400, null, "approved_text_sha256 mismatch"))

        assertTrue(OutboundSenderRules.isInvalidEditReasonError(400, "invalid_edit_reason", "msg"))
        assertTrue(OutboundSenderRules.isInvalidEditReasonError(400, null, "invalid edit_reason supplied"))

        assertTrue(OutboundSenderRules.isVoiceGateError(409, "approved_text_mismatch", ""))
        assertTrue(OutboundSenderRules.isVoiceGateError(400, "voice_lint_ack_required", ""))
        assertTrue(OutboundSenderRules.isVoiceGateError(400, "invalid_edit_reason", ""))
        assertFalse(OutboundSenderRules.isVoiceGateError(400, "invalid_sender_selection", "selected_sender"))
    }

    /** A send card drafted at 09:00: the hub stamps `reconfirm_after` 30 minutes later. */
    private fun sendCard(reconfirmAfter: String? = "2026-12-30T09:30:00Z") = Interaction(
        id = "ix-send-1",
        machineId = "m1",
        sessionId = "s1",
        kind = "permission",
        toolName = "message_send",
        editableText = "Draft body",
        createdAt = "2026-12-30T09:00:00Z",
        reconfirmAfter = reconfirmAfter,
        outwardWrite = true,
    )

    private val freshNow = Instant.parse("2026-12-30T09:29:59Z")
    private val staleNow = Instant.parse("2026-12-30T09:30:00Z")
    private val hoursLater = Instant.parse("2026-12-30T15:00:00Z")

    @Test
    fun sendCardNeedsSecondConfirmationOnlyOnceReconfirmAfterIsReached() {
        val card = sendCard()
        assertTrue(card.hasSendReconfirm)
        assertEquals(Instant.parse("2026-12-30T09:00:00Z"), card.sendDraftedAt)
        assertFalse(card.needsSendReconfirm(freshNow))
        assertTrue(card.needsSendReconfirm(staleNow))
        assertTrue(card.needsSendReconfirm(hoursLater))
        // A hub that sends offsets is read the same way.
        assertTrue(sendCard(reconfirmAfter = "2026-12-30T17:30:00+08:00").needsSendReconfirm(staleNow))

        // Without the field the rule does not apply: an ordinary permission, or a card of another kind.
        val ordinary = sendCard(reconfirmAfter = null)
        assertFalse(ordinary.hasSendReconfirm)
        assertNull(ordinary.sendDraftedAt)
        assertFalse(ordinary.needsSendReconfirm(hoursLater))
        assertFalse(card.copy(kind = "question").needsSendReconfirm(hoursLater))

        // The drafted time falls back to 30 minutes before the reconfirmation moment.
        assertEquals(Instant.parse("2026-12-30T09:00:00Z"), card.copy(createdAt = null).sendDraftedAt)
    }

    @Test
    fun staleSendCardBlocksQuickAllowWhileAFreshOneDoesNot() {
        // Under U1-V2, outward cards always block quick Allow even while fresh.
        val outward = sendCard()
        assertTrue(outward.blocksQuickAllow(freshNow))
        assertTrue(outward.blocksQuickAllow(staleNow))

        // Isolate reconfirm_after gating without U1-V2 outward flags: fresh allows quick Allow, stale blocks it.
        val card = sendCard().copy(outwardWrite = null, editableText = null)
        assertFalse(card.blocksQuickAllow(freshNow))
        assertTrue(card.blocksQuickAllow(staleNow))
        assertTrue(card.blocksQuickAllow(hoursLater))
        assertFalse(card.copy(reconfirmAfter = null).blocksQuickAllow(hoursLater))
        // The property reads the current time: a card whose moment is long past is never quick-allowable.
        assertTrue(card.copy(reconfirmAfter = "2020-01-01T00:30:00Z").blocksQuickAllow)
        assertFalse(card.copy(reconfirmAfter = "2999-01-01T00:30:00Z").blocksQuickAllow)
    }

    @Test
    fun allowOnAStaleSendCardIsRefusedUntilTheOwnerConfirmsAndThenCarriesAckStale() {
        val card = sendCard()
        val fresh = AnswerContext(now = freshNow)
        val stale = AnswerContext(now = hoursLater)

        // Fresh: a single Allow sends it and carries no acknowledgement.
        val bare = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), fresh)
        assertTrue(bare.allowed)
        assertEquals(true, bare.resolution?.allow)
        assertNull(bare.resolution?.ackStale)

        // Stale: refused without the owner's second confirmation, allowed with it.
        assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), stale).allowed)
        assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), AnswerContext(now = staleNow)).allowed)
        val confirmed = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(ackStale = true), stale)
        assertTrue(confirmed.allowed)
        assertEquals(true, confirmed.resolution?.allow)
        assertEquals(true, confirmed.resolution?.ackStale)

        // The hub measures by its own clock: a confirmation it asked for is sent even where this phone says fresh.
        assertEquals(true, AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(ackStale = true), fresh).resolution?.ackStale)

        // No quick entry can confirm, and a stale send card is never allowed for good.
        for (entry in AnswerEntry.entries.filter { it != AnswerEntry.Conversation }) {
            assertFalse(entry.wire, AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(ackStale = true), stale.copy(entry = entry)).allowed)
            assertFalse(entry.wire, AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(), stale.copy(entry = entry)).allowed)
        }
        assertFalse(AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(), stale).allowed)
        assertFalse(AnswerBuilder.build(card, AnswerAction.Always, AnswerDraft(ackStale = true), stale).allowed)

        // A card the rule does not apply to never sends the field.
        val ordinary = AnswerBuilder.build(sendCard(reconfirmAfter = null), AnswerAction.Allow, AnswerDraft(ackStale = true), stale)
        assertTrue(ordinary.allowed)
        assertNull(ordinary.resolution?.ackStale)
    }

    @Test
    fun denyAndDismissOnAStaleSendCardAreNeverHeldBackAndNeverCarryAckStale() {
        val card = sendCard()
        val stale = AnswerContext(now = hoursLater)
        for (draft in listOf(AnswerDraft(message = "not now"), AnswerDraft(message = "not now", ackStale = true))) {
            val deny = AnswerBuilder.build(card, AnswerAction.Deny, draft, stale)
            assertTrue(deny.allowed)
            assertEquals(false, deny.resolution?.allow)
            assertEquals("not now", deny.resolution?.message)
            assertNull(deny.resolution?.ackStale)
        }
        val quickDeny = AnswerBuilder.build(card, AnswerAction.Deny, AnswerDraft(), stale.copy(entry = AnswerEntry.Notification))
        assertTrue(quickDeny.allowed)
        assertNull(quickDeny.resolution?.ackStale)

        val dismiss = AnswerBuilder.build(card, AnswerAction.Dismiss, AnswerDraft(ackStale = true), stale)
        assertTrue(dismiss.allowed)
        assertEquals(true, dismiss.resolution?.dismiss)
        assertNull(dismiss.resolution?.ackStale)
    }

    @Test
    fun staleSendCardWithHardBlocksNeedsBothAcknowledgements() {
        val card = voiceCard().copy(createdAt = "2026-12-30T09:00:00Z", reconfirmAfter = "2026-12-30T09:30:00Z")
        val stale = AnswerContext(now = hoursLater)
        assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(ackHardBlocks = true), stale).allowed)
        assertFalse(AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(ackStale = true), stale).allowed)
        val both = AnswerBuilder.build(card, AnswerAction.Allow, AnswerDraft(ackHardBlocks = true, ackStale = true), stale)
        assertTrue(both.allowed)
        assertEquals(true, both.resolution?.ackHardBlocks)
        assertEquals(true, both.resolution?.ackStale)
    }

    @Test
    fun sendReconfirmRequiredErrorMatchesByCodeAndBy409Message() {
        assertTrue(OutboundSenderRules.isSendReconfirmRequiredError(409, "send_reconfirm_required", "msg"))
        assertTrue(OutboundSenderRules.isSendReconfirmRequiredError(400, "send_reconfirm_required", null))
        assertTrue(OutboundSenderRules.isSendReconfirmRequiredError(409, null, "send_reconfirm_required"))
        assertFalse(OutboundSenderRules.isSendReconfirmRequiredError(400, null, "send_reconfirm_required"))
        assertFalse(OutboundSenderRules.isSendReconfirmRequiredError(409, "approved_text_mismatch", "HTTP 409"))
        // It is not a voice-gate refusal: nothing about the text or its warnings changed.
        assertFalse(OutboundSenderRules.isVoiceGateError(409, "send_reconfirm_required", ""))
    }
}
