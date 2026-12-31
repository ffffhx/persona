package persona.feature.chat

import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.ExperimentalLayoutApi
import androidx.compose.foundation.layout.FlowRow
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.remember
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.compose.collectAsStateWithLifecycle
import persona.core.contracts.Todo
import persona.core.designsystem.AssistantTrayMark
import persona.core.designsystem.AssistantTrayTone
import persona.core.designsystem.JButton
import persona.core.designsystem.JButtonKind
import persona.core.designsystem.JButtonSize
import persona.core.designsystem.JDialog
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JTextField
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.stableAlpha
import persona.core.domain.tasks.NeedsYouEntry
import persona.core.domain.tasks.TasksStore

/** State holder for the verification "Return" (rework) dialog hoisted outside the scrollable tray list. */
@androidx.compose.runtime.Stable
internal class VerifyReturnDialogState {
    var target by mutableStateOf<Todo?>(null)
}

/**
 * Renders the calm "To verify" tray list for completed tasks accepted by their supervisor awaiting optional
 * owner verification (`user_check`), matching PC Web `AssistantTrayContents` (`tray === "verify"`).
 */
internal fun LazyListScope.verifyTrayItems(
    verifyEntries: List<NeedsYouEntry.Task>,
    progressByTodo: Map<String, TrayProgress>,
    acceptVerificationsUi: AcceptVerificationsUiState,
    host: AssistantTaskHost,
    enabled: Boolean,
    taskBusy: Set<String>,
    awaitingRecheck: Map<String, String?>,
    onRequestReturn: (Todo) -> Unit,
) {
    acceptVerificationsUi.feedback?.let { banner ->
        item(key = "verify:accept-all-feedback") {
            AcceptVerificationsFeedbackStrip(banner, onDismiss = acceptVerificationsUi::clearFeedback)
        }
    }
    if (verifyEntries.isEmpty()) {
        item(key = "verify:empty") {
            JEmptyState(
                stringResource(R.string.chat_tray_verify_empty),
                "",
                icon = PersonaIcons.success,
            )
        }
        return
    }
    items(verifyEntries, key = { "verify:${it.key}" }) { entry ->
        val todo = entry.todo
        if (todo.ask?.askedAt?.isNotBlank() == true) {
            Box(Modifier.testTag("assistant-verify-task-${todo.id}")) {
                TaskOwnerDecision(
                    todo = todo,
                    host = host,
                    enabled = enabled,
                    onOpen = { openTask(host, todo) },
                    onRequestReturn = onRequestReturn,
                )
            }
        } else {
            TrayVerifyRow(
                todo = todo,
                host = host,
                row = progressByTodo[todo.id],
                enabled = enabled,
                taskBusy = taskBusy,
                awaitingRecheck = awaitingRecheck,
                onRequestReturn = onRequestReturn,
            )
        }
    }
}

/**
 * Calm verification row for a `user_check` task whose explicit ask round is absent (e.g., recovered or legacy
 * ledger), matching Web `VerifyPassRow`: tapping opens the task detail sheet, with inline Pass and Return actions.
 */
@OptIn(ExperimentalLayoutApi::class)
@Composable
private fun TrayVerifyRow(
    todo: Todo,
    host: AssistantTaskHost,
    row: TrayProgress?,
    enabled: Boolean,
    taskBusy: Set<String>,
    awaitingRecheck: Map<String, String?>,
    onRequestReturn: (Todo) -> Unit,
) {
    val palette = PersonaTheme.palette
    val resources = LocalResources.current
    val shape = PersonaTheme.shapes.controlShape
    val recheck = todo.supervision?.acceptanceRecheck
    val localAwaitingRecheck = todo.id in awaitingRecheck &&
        awaitingRecheck[todo.id].let { seen ->
            seen == null || todo.supervision?.updatedAt == null || todo.supervision?.updatedAt == seen
        }
    val recheckWaiting = recheck != null || localAwaitingRecheck
    val passing = "accept:${todo.id}" in taskBusy
    val note = todo.supervision?.reviews?.lastOrNull()?.note?.takeIf(String::isNotBlank)
    val subtitle = recheck?.let { acceptanceRecheckHeadline(it) } ?: note ?: row?.text.orEmpty()
    Column(
        Modifier
            .fillMaxWidth()
            .clip(shape)
            .then(if (enabled) Modifier.clickable(role = Role.Button, onClick = { openTask(host, todo) }) else Modifier)
            .stableAlpha(if (enabled) 1f else 0.45f)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .testTag("assistant-verify-task-${todo.id}"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        Row(
            Modifier.fillMaxWidth().heightIn(min = Tokens.MinTouch.android),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
                AssistantTrayMark(AssistantTrayTone.Verify)
            }
            Column(Modifier.weight(1f), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Text(
                    todo.title,
                    style = PersonaTheme.type.callout.copy(fontWeight = FontWeight.Medium),
                    color = palette.ink,
                    maxLines = 1,
                    overflow = TextOverflow.Ellipsis,
                )
                if (subtitle.isNotBlank()) {
                    Text(
                        subtitle,
                        style = PersonaTheme.type.caption,
                        color = palette.ink2,
                        maxLines = 2,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
        }
        if (recheckWaiting) {
            AcceptanceRecheckStatus(recheck = recheck, todoId = todo.id)
        }
        FlowRow(
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            JButton(
                text = stringResource(R.string.chat_tray_pass),
                onClick = {
                    host.tasks.passVerificationTask(todo, host.onError) {
                        host.onError(IllegalStateException(resources.getString(R.string.chat_tray_accept_changed)))
                    }
                },
                modifier = Modifier.testTag("assistant-accept-${todo.id}"),
                kind = JButtonKind.Primary,
                size = JButtonSize.Small,
                enabled = enabled && !recheckWaiting && !passing,
                loading = passing,
            )
            VerifyReturnButton(
                todo = todo,
                host = host,
                enabled = enabled && !recheckWaiting && !passing,
                onRequestReturn = onRequestReturn,
            )
            JButton(
                text = stringResource(R.string.chat_link_open),
                onClick = { openTask(host, todo) },
                modifier = Modifier.testTag("assistant-open-${todo.id}"),
                kind = JButtonKind.Secondary,
                size = JButtonSize.Small,
                enabled = enabled,
            )
        }
    }
}

/**
 * Secondary "Return" action for `user_check` tasks (matching Web `GoalReturn`): prompts for a short rework reason
 * and routes it back to the task's origin conversation.
 */
@Composable
internal fun VerifyReturnButton(
    todo: Todo,
    host: AssistantTaskHost,
    enabled: Boolean,
    modifier: Modifier = Modifier,
    onRequestReturn: ((Todo) -> Unit)? = null,
) {
    val targetConversation = todo.origin?.takeIf(String::isNotBlank) ?: host.conversation.takeIf(String::isNotBlank) ?: return
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    val returning = TasksStore.returnKey(todo.id) in busy
    var localTarget by remember(todo.id) { mutableStateOf<Todo?>(null) }
    JButton(
        text = stringResource(R.string.chat_tray_return),
        onClick = {
            if (onRequestReturn != null) onRequestReturn(todo)
            else localTarget = todo
        },
        modifier = modifier.testTag("assistant-return-${todo.id}"),
        kind = JButtonKind.Secondary,
        size = JButtonSize.Small,
        enabled = enabled && !returning,
        loading = returning,
    )
    localTarget?.let { active ->
        VerifyReturnDialog(
            todo = active,
            targetConversation = targetConversation,
            host = host,
            onDismiss = { localTarget = null },
        )
    }
}

@Composable
internal fun VerifyReturnDialogHost(
    state: VerifyReturnDialogState,
    host: AssistantTaskHost,
) {
    val todo = state.target ?: return
    val targetConversation = todo.origin?.takeIf(String::isNotBlank) ?: host.conversation.takeIf(String::isNotBlank) ?: return
    VerifyReturnDialog(
        todo = todo,
        targetConversation = targetConversation,
        host = host,
        onDismiss = { state.target = null },
    )
}

@Composable
private fun VerifyReturnDialog(
    todo: Todo,
    targetConversation: String,
    host: AssistantTaskHost,
    onDismiss: () -> Unit,
) {
    val busy by host.tasks.busy.collectAsStateWithLifecycle()
    val returning = TasksStore.returnKey(todo.id) in busy
    val resources = LocalResources.current
    var reason by remember(todo.id) { mutableStateOf("") }
    JDialog(
        onDismiss = { if (!returning) onDismiss() },
        title = stringResource(R.string.chat_tray_return_title),
        confirm = stringResource(R.string.chat_tray_return) to {
            val trimmed = reason.trim()
            if (trimmed.isNotEmpty() && !returning) {
                val message = resources.getString(R.string.chat_tray_return_message, trimmed)
                host.tasks.returnVerificationTask(
                    todo = todo,
                    conversation = targetConversation,
                    message = message,
                    onError = host.onError,
                    onDone = onDismiss,
                )
            }
        },
        confirmEnabled = reason.isNotBlank() && !returning,
        confirmLoading = returning,
        dismissEnabled = !returning,
    ) {
        JTextField(
            value = reason,
            onValueChange = { if (it.length <= 1000) reason = it },
            modifier = Modifier.fillMaxWidth().testTag("assistant-return-reason-${todo.id}"),
            label = stringResource(R.string.chat_tray_return_reason),
            minLines = 2,
            maxLines = 4,
            enabled = !returning,
        )
    }
}
