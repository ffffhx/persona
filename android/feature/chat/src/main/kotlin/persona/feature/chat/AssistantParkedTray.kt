package persona.feature.chat

import androidx.compose.foundation.background
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.Arrangement
import androidx.compose.foundation.layout.Box
import androidx.compose.foundation.layout.Column
import androidx.compose.foundation.layout.Row
import androidx.compose.foundation.layout.fillMaxWidth
import androidx.compose.foundation.layout.heightIn
import androidx.compose.foundation.layout.padding
import androidx.compose.foundation.layout.size
import androidx.compose.foundation.lazy.LazyListScope
import androidx.compose.foundation.lazy.items
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.Composable
import androidx.compose.runtime.Stable
import androidx.compose.runtime.getValue
import androidx.compose.runtime.mutableStateOf
import androidx.compose.runtime.setValue
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.LocalConfiguration
import androidx.compose.ui.platform.LocalResources
import androidx.compose.ui.platform.LocalUriHandler
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.pluralStringResource
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.semantics.semantics
import androidx.compose.ui.semantics.stateDescription
import androidx.compose.ui.text.font.FontWeight
import androidx.compose.ui.text.style.TextOverflow
import java.net.URI
import java.time.Instant
import java.time.ZoneId
import java.util.Locale
import kotlin.math.abs
import persona.core.contracts.Todo
import persona.core.contracts.generated.TodoWait
import persona.core.contracts.generated.TodoWaitKind
import persona.core.contracts.parseTime
import persona.core.designsystem.JDivider
import persona.core.designsystem.JEmptyState
import persona.core.designsystem.JIcon
import persona.core.designsystem.JTextButton
import persona.core.designsystem.PersonaTheme
import persona.core.designsystem.Tokens
import persona.core.designsystem.icons.PersonaIcons
import persona.core.designsystem.naturalWaitBlockerSummary
import persona.core.designsystem.naturalWaitKindLabel
import persona.core.designsystem.naturalWaitSummary
import persona.core.domain.tasks.ParkedTaskGroup
import persona.core.domain.tasks.RunningEntry
import persona.core.domain.tasks.groupParkedTasks
import persona.core.domain.tasks.openMergePRs
import persona.core.domain.tasks.parkedWaitStartMs
import persona.core.domain.tasks.parseAndFormatWaitDateTarget

private const val ParkedWaitSeparator = " · "

@Stable
internal class ParkedTrayUiState {
    var expandedSubtaskGroupIds by mutableStateOf(emptySet<String>())
        private set
    var expandedWaitDetailIds by mutableStateOf(emptySet<String>())
        private set

    fun toggleSubtasks(todoId: String) {
        expandedSubtaskGroupIds = if (todoId in expandedSubtaskGroupIds) {
            expandedSubtaskGroupIds - todoId
        } else {
            expandedSubtaskGroupIds + todoId
        }
    }

    fun toggleWaitDetails(todoId: String) {
        expandedWaitDetailIds = if (todoId in expandedWaitDetailIds) {
            expandedWaitDetailIds - todoId
        } else {
            expandedWaitDetailIds + todoId
        }
    }
}

internal fun LazyListScope.parkedTrayItems(
    parked: List<RunningEntry>,
    allTodos: List<Todo>,
    nowMs: Long,
    host: AssistantTaskHost,
    uiState: ParkedTrayUiState,
) {
    if (parked.isEmpty()) {
        item(key = "parked:empty") {
            JEmptyState(
                stringResource(R.string.chat_tray_parked_empty),
                "",
                icon = PersonaIcons.backgroundWaiting,
            )
        }
        return
    }
    val groups = groupParkedTasks(parked, allTodos, nowMs)
    val todoById = allTodos.associateBy { it.id }
    items(groups, key = { "parked:${it.item.key}" }) { group ->
        val parentId = group.item.todo.id
        ParkedTaskGroupCard(
            group = group,
            todoById = todoById,
            nowMs = nowMs,
            host = host,
            subtasksExpanded = parentId in uiState.expandedSubtaskGroupIds,
            onToggleSubtasks = { uiState.toggleSubtasks(parentId) },
            expandedWaitDetailIds = uiState.expandedWaitDetailIds,
            onToggleWaitDetails = uiState::toggleWaitDetails,
        )
    }
}

@Composable
private fun ParkedTaskGroupCard(
    group: ParkedTaskGroup,
    todoById: Map<String, Todo>,
    nowMs: Long,
    host: AssistantTaskHost,
    subtasksExpanded: Boolean,
    onToggleSubtasks: () -> Unit,
    expandedWaitDetailIds: Set<String>,
    onToggleWaitDetails: (String) -> Unit,
) {
    val palette = PersonaTheme.palette
    val parentTodo = group.item.todo
    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("assistant-parked-group-${parentTodo.id}"),
    ) {
        ParkedTaskRow(
            todo = parentTodo,
            todoById = todoById,
            nowMs = nowMs,
            host = host,
            subtaskCount = group.subtasks.size,
            subtasksExpanded = subtasksExpanded,
            onToggleSubtasks = if (group.subtasks.isNotEmpty()) onToggleSubtasks else null,
            waitDetailsExpanded = parentTodo.id in expandedWaitDetailIds,
            onToggleWaitDetails = { onToggleWaitDetails(parentTodo.id) },
        )
        if (subtasksExpanded && group.subtasks.isNotEmpty()) {
            Column(
                modifier = Modifier
                    .fillMaxWidth()
                    .background(palette.sunken.copy(alpha = 0.45f))
                    .padding(start = Tokens.Space.l)
                    .testTag("assistant-parked-subtasks-${parentTodo.id}"),
            ) {
                for (child in group.subtasks) {
                    JDivider(Modifier.padding(horizontal = Tokens.Space.m))
                    ParkedTaskRow(
                        todo = child.todo,
                        todoById = todoById,
                        nowMs = nowMs,
                        host = host,
                        subtaskCount = 0,
                        subtasksExpanded = false,
                        onToggleSubtasks = null,
                        waitDetailsExpanded = child.todo.id in expandedWaitDetailIds,
                        onToggleWaitDetails = { onToggleWaitDetails(child.todo.id) },
                    )
                }
            }
        }
        JDivider(Modifier.padding(horizontal = Tokens.Space.m))
    }
}

@Composable
private fun ParkedTaskRow(
    todo: Todo,
    todoById: Map<String, Todo>,
    nowMs: Long,
    host: AssistantTaskHost,
    subtaskCount: Int,
    subtasksExpanded: Boolean,
    onToggleSubtasks: (() -> Unit)?,
    waitDetailsExpanded: Boolean,
    onToggleWaitDetails: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val nowInstant = Instant.ofEpochMilli(nowMs)
    val zone = ZoneId.systemDefault()
    val locale = LocalConfiguration.current.locales[0]
    val wait = todo.wait
    val openPrs = if (wait == null) todo.openMergePRs(nowMs) else emptyList()
    val isPr = wait?.kind == TodoWaitKind.PrMerge || wait?.kind == TodoWaitKind.MergeReview || openPrs.isNotEmpty()
    val prReference = wait?.url?.takeIf { trayPullRequestNumber(it) != null }
        ?: openPrs.firstOrNull()?.url?.takeIf { trayPullRequestNumber(it) != null }
        ?: todo.prUrl?.takeIf { trayPullRequestNumber(it) != null }
    val prNumber = prReference?.let(::trayPullRequestNumber)
    val untilInstant = parseTime(wait?.until)
    val overdue = untilInstant != null && !untilInstant.isAfter(nowInstant)
    val summaryText = parkedWaitSummaryText(todo, wait, prNumber, nowInstant, zone, locale)
    val ageText = parkedWaitStartMs(todo, nowMs)?.let { startMs ->
        formatParkedWaitAge(startMs, nowMs)
    }
    val hasDetails = hasParkedWaitDetails(wait, summaryText)

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .testTag("assistant-parked-row-${todo.id}")
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.xs),
    ) {
        Row(
            modifier = Modifier.fillMaxWidth(),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
        ) {
            Row(
                modifier = Modifier
                    .weight(1f)
                    .heightIn(min = Tokens.MinTouch.android)
                    .clip(PersonaTheme.shapes.controlShape)
                    .clickable(role = Role.Button) { openTask(host, todo) }
                    .padding(vertical = Tokens.Space.xs),
                verticalAlignment = Alignment.CenterVertically,
                horizontalArrangement = Arrangement.spacedBy(Tokens.Space.s),
            ) {
                Box(Modifier.size(Tokens.Size.iconXS), contentAlignment = Alignment.Center) {
                    JIcon(
                        if (isPr) PersonaIcons.gitBranch else PersonaIcons.backgroundWaiting,
                        decorative = true,
                        size = Tokens.Size.markS,
                        tint = if (overdue) palette.cautionText else palette.ink3,
                    )
                }
                Column(
                    modifier = Modifier.weight(1f),
                    verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
                ) {
                    Row(
                        verticalAlignment = Alignment.CenterVertically,
                        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                    ) {
                        Text(
                            text = todo.title,
                            modifier = Modifier.weight(1f, fill = false),
                            style = PersonaTheme.type.bodyStrong,
                            color = palette.ink,
                            maxLines = 1,
                            overflow = TextOverflow.Ellipsis,
                        )
                        if (prNumber != null) {
                            Text(
                                text = stringResource(R.string.chat_tray_pr_number, prNumber),
                                modifier = Modifier.testTag("assistant-parked-pr-${todo.id}"),
                                style = PersonaTheme.type.micro,
                                color = palette.ink3,
                                maxLines = 1,
                            )
                        }
                    }
                    val metaParts = buildList {
                        add(summaryText)
                        if (ageText != null) add(ageText)
                        if (overdue) add(stringResource(R.string.chat_tray_parked_follow_up_due))
                    }
                    Text(
                        text = metaParts.joinToString(ParkedWaitSeparator),
                        modifier = Modifier.testTag("assistant-parked-summary-${todo.id}"),
                        style = PersonaTheme.type.caption,
                        color = if (overdue) palette.cautionText else palette.ink2,
                        maxLines = if (waitDetailsExpanded) 3 else 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
            }
            if (subtaskCount > 0 && onToggleSubtasks != null) {
                ParkedSubtasksToggleChip(
                    todoId = todo.id,
                    subtaskCount = subtaskCount,
                    expanded = subtasksExpanded,
                    onClick = onToggleSubtasks,
                )
            }
            if (hasDetails) {
                ParkedWaitDetailsToggle(
                    todoId = todo.id,
                    expanded = waitDetailsExpanded,
                    onClick = onToggleWaitDetails,
                )
            }
        }
        if (waitDetailsExpanded && wait != null && hasDetails) {
            ParkedWaitDetailsBlock(
                todoId = todo.id,
                wait = wait,
                summaryText = summaryText,
                todoById = todoById,
                nowInstant = nowInstant,
                zone = zone,
                locale = locale,
                host = host,
            )
        }
    }
}

@Composable
private fun ParkedSubtasksToggleChip(
    todoId: String,
    subtaskCount: Int,
    expanded: Boolean,
    onClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val stateDesc = stringResource(if (expanded) R.string.chat_tray_expanded else R.string.chat_tray_collapsed)
    val shape = RoundedCornerShape(PersonaTheme.shapes.chip)
    Box(
        modifier = Modifier
            .heightIn(min = Tokens.MinTouch.android)
            .clip(shape)
            .clickable(role = Role.Button, onClick = onClick)
            .semantics { stateDescription = stateDesc }
            .testTag("assistant-parked-subtasks-toggle-$todoId"),
        contentAlignment = Alignment.Center,
    ) {
        Row(
            modifier = Modifier
                .clip(shape)
                .background(palette.sunken)
                .padding(horizontal = Tokens.Space.s, vertical = Tokens.Space.xxs),
            verticalAlignment = Alignment.CenterVertically,
            horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
        ) {
            Text(
                text = pluralStringResource(R.plurals.chat_tray_parked_subtasks, subtaskCount, subtaskCount),
                style = PersonaTheme.type.micro.copy(fontWeight = FontWeight.Medium),
                color = palette.ink2,
                maxLines = 1,
                softWrap = false,
            )
            JIcon(
                if (expanded) PersonaIcons.collapse else PersonaIcons.expand,
                null,
                size = Tokens.Size.markXS,
                tint = palette.ink3,
            )
        }
    }
}

@Composable
private fun ParkedWaitDetailsToggle(
    todoId: String,
    expanded: Boolean,
    onClick: () -> Unit,
) {
    val palette = PersonaTheme.palette
    val stateDesc = stringResource(if (expanded) R.string.chat_tray_expanded else R.string.chat_tray_collapsed)
    Row(
        modifier = Modifier
            .heightIn(min = Tokens.MinTouch.android)
            .clip(PersonaTheme.shapes.controlShape)
            .clickable(role = Role.Button, onClick = onClick)
            .semantics { stateDescription = stateDesc }
            .testTag("assistant-parked-wait-toggle-$todoId")
            .padding(horizontal = Tokens.Space.xs),
        verticalAlignment = Alignment.CenterVertically,
        horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        Text(
            text = stringResource(if (expanded) R.string.chat_tray_parked_hide_details else R.string.chat_tray_parked_details),
            style = PersonaTheme.type.micro,
            color = palette.ink3,
            maxLines = 1,
            softWrap = false,
        )
        JIcon(
            if (expanded) PersonaIcons.collapse else PersonaIcons.expand,
            null,
            size = Tokens.Size.markXS,
            tint = palette.ink3,
        )
    }
}

@Composable
private fun ParkedWaitDetailsBlock(
    todoId: String,
    wait: TodoWait,
    summaryText: String,
    todoById: Map<String, Todo>,
    nowInstant: Instant,
    zone: ZoneId,
    locale: Locale,
    host: AssistantTaskHost,
) {
    val palette = PersonaTheme.palette
    val links = LocalUriHandler.current
    val blockers = naturalWaitBlockerSummary(wait.prBlockers)
    val wakeAt = wait.wakeAt?.trim()?.takeIf(String::isNotEmpty)?.let { raw ->
        parseAndFormatWaitDateTarget(raw, nowInstant, zone, locale) ?: raw
    }
    val wakeAtInstant = parseTime(wait.wakeAt)
    val untilInstant = parseTime(wait.until)
    val untilDistinct = untilInstant != null && (wakeAtInstant == null || abs(untilInstant.epochSecond - wakeAtInstant.epochSecond) >= 1)
    val untilText = if (untilDistinct) {
        wait.until?.trim()?.takeIf(String::isNotEmpty)?.let { raw ->
            parseAndFormatWaitDateTarget(raw, nowInstant, zone, locale) ?: raw
        }
    } else null
    val untilDue = untilInstant != null && !untilInstant.isAfter(nowInstant)
    val contact = wait.contact
    val contactUrl = safeHttpUrl(contact?.url)
    val sourceUrl = safeHttpUrl(wait.url)?.takeUnless { it == contactUrl }
    val isPr = wait.kind == TodoWaitKind.PrMerge || wait.kind == TodoWaitKind.MergeReview
    val reason = wait.reason?.trim()?.takeIf { it.isNotEmpty() && it != summaryText }
    val wakeCondition = wait.wakeCondition?.trim()?.takeIf(String::isNotEmpty)
    val step = wait.step?.trim()?.takeIf(String::isNotEmpty)
    val handoffId = wait.handoffTodoId?.raw?.trim()?.takeIf(String::isNotEmpty)
    val handoffTodo = handoffId?.let { todoById[it] }
    val watch = wait.watch

    Column(
        modifier = Modifier
            .fillMaxWidth()
            .padding(start = Tokens.Space.l, bottom = Tokens.Space.xs)
            .testTag("assistant-parked-wait-details-$todoId"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs),
    ) {
        step?.let {
            Text(
                text = stringResource(R.string.chat_tray_parked_from_step, it),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
            )
        }
        blockers?.let {
            Text(
                text = it,
                style = PersonaTheme.type.caption,
                color = palette.ink2,
            )
        }
        wakeCondition?.let {
            Text(
                text = stringResource(R.string.chat_tray_parked_wake_when, it),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
            )
        }
        wakeAt?.let {
            val resId = if (wait.kind == TodoWaitKind.UsageLimit) R.string.chat_tray_parked_resets else R.string.chat_tray_parked_recheck
            Text(
                text = stringResource(resId, it),
                style = PersonaTheme.type.caption,
                color = palette.ink2,
            )
        }
        reason?.let {
            Text(
                text = it,
                style = PersonaTheme.type.caption,
                color = palette.ink2,
            )
        }
        untilText?.let {
            Text(
                text = stringResource(if (untilDue) R.string.chat_tray_parked_check_in_due else R.string.chat_tray_parked_deadline, it),
                style = PersonaTheme.type.caption,
                color = if (untilDue) palette.cautionText else palette.ink3,
            )
        }
        watch?.let { w ->
            val machine = w.machine.trim()
            if (machine.isNotEmpty() && w.intervalS > 0) {
                Text(
                    text = stringResource(R.string.chat_tray_parked_watch_machine, machine, w.intervalS),
                    style = PersonaTheme.type.caption,
                    color = palette.ink3,
                )
            }
            w.observation?.failure?.message?.trim()?.takeIf(String::isNotEmpty)?.let { msg ->
                Text(
                    text = msg,
                    style = PersonaTheme.type.caption,
                    color = palette.cautionText,
                )
            }
        }
        contact?.channel?.trim()?.takeIf(String::isNotEmpty)?.let { channel ->
            val sentTime = contact.sentAt?.trim()?.takeIf(String::isNotEmpty)?.let { raw ->
                parseAndFormatWaitDateTarget(raw, nowInstant, zone, locale) ?: raw
            }
            val meta = listOfNotNull(contact.sender?.trim()?.takeIf(String::isNotEmpty), sentTime)
                .joinToString(ParkedWaitSeparator)
            Text(
                text = if (meta.isEmpty()) stringResource(R.string.chat_tray_parked_sent_via, channel)
                else stringResource(R.string.chat_tray_parked_sent_via_meta, channel, meta),
                style = PersonaTheme.type.caption,
                color = palette.ink3,
            )
            contact.request?.trim()?.takeIf(String::isNotEmpty)?.let { req ->
                Text(
                    text = req,
                    style = PersonaTheme.type.caption,
                    color = palette.ink2,
                )
            }
            contactUrl?.let { url ->
                JTextButton(
                    stringResource(R.string.chat_tray_parked_open_message),
                    { val _ = runCatching { links.openUri(url) } },
                    icon = PersonaIcons.openDocument,
                )
            }
        }
        handoffTodo?.let { targetTodo ->
            JTextButton(
                targetTodo.title.ifBlank { targetTodo.id },
                { openTask(host, targetTodo) },
                icon = PersonaIcons.openDocument,
            )
        }
        sourceUrl?.let { url ->
            JTextButton(
                stringResource(if (isPr) R.string.chat_tray_parked_view_pr else R.string.chat_tray_parked_open_source),
                { val _ = runCatching { links.openUri(url) } },
                icon = PersonaIcons.openDocument,
            )
        }
    }
}

@Composable
private fun parkedWaitSummaryText(
    todo: Todo,
    wait: TodoWait?,
    prNumber: String?,
    nowInstant: Instant,
    zone: ZoneId,
    locale: Locale,
): String {
    if (wait != null) {
        return naturalWaitSummary(wait, nowInstant, zone, locale)
    }
    if (prNumber != null) {
        val label = stringResource(R.string.chat_tray_pr_number, prNumber)
        return LocalResources.current.getString(
            persona.core.designsystem.R.string.designsystem_wait_summary_pr_merge,
            label,
        )
    }
    if (todo.openMergePRs(nowInstant.toEpochMilli()).isNotEmpty()) {
        return naturalWaitKindLabel(TodoWaitKind.PrMerge)
    }
    return naturalWaitKindLabel(TodoWaitKind.Parked)
}

@Composable
private fun formatParkedWaitAge(startMs: Long, nowMs: Long): String {
    val minutes = ((nowMs - startMs).coerceAtLeast(0L) / 60_000L).toInt()
    val age = when {
        minutes < 1 -> stringResource(R.string.chat_tray_parked_age_just_now)
        minutes < 60 -> pluralStringResource(R.plurals.chat_tray_parked_age_minutes, minutes, minutes)
        minutes < 1440 -> {
            val hours = minutes / 60
            pluralStringResource(R.plurals.chat_tray_parked_age_hours, hours, hours)
        }
        else -> {
            val days = minutes / 1440
            pluralStringResource(R.plurals.chat_tray_parked_age_days, days, days)
        }
    }
    return stringResource(R.string.chat_tray_parked_waiting_age, age)
}

private fun hasParkedWaitDetails(wait: TodoWait?, summaryText: String): Boolean {
    if (wait == null) return false
    if (!wait.wakeCondition.isNullOrBlank()) return true
    if (!wait.wakeAt.isNullOrBlank() || !wait.until.isNullOrBlank()) return true
    if (!wait.prBlockers.isNullOrEmpty()) return true
    if (!wait.step.isNullOrBlank()) return true
    if (wait.contact?.channel?.isNotBlank() == true) return true
    if (safeHttpUrl(wait.url) != null) return true
    if (wait.watch != null) return true
    if (wait.handoffTodoId?.raw?.isNotBlank() == true) return true
    val reason = wait.reason?.trim()
    return !reason.isNullOrEmpty() && reason != summaryText
}

private fun safeHttpUrl(raw: String?): String? {
    val text = raw?.trim()?.takeIf(String::isNotEmpty) ?: return null
    val uri = runCatching { URI(text) }.getOrNull() ?: return null
    if (uri.scheme?.lowercase() !in setOf("http", "https")) return null
    return uri.toString()
}
