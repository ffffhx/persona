package persona.feature.machines

import androidx.compose.foundation.background
import androidx.compose.foundation.border
import androidx.compose.foundation.clickable
import androidx.compose.foundation.layout.*
import androidx.compose.foundation.shape.RoundedCornerShape
import androidx.compose.material3.Text
import androidx.compose.runtime.*
import androidx.compose.ui.Alignment
import androidx.compose.ui.Modifier
import androidx.compose.ui.draw.clip
import androidx.compose.ui.platform.testTag
import androidx.compose.ui.res.stringResource
import androidx.compose.ui.semantics.Role
import androidx.compose.ui.text.style.TextOverflow
import androidx.lifecycle.Lifecycle
import androidx.lifecycle.compose.LocalLifecycleOwner
import androidx.lifecycle.repeatOnLifecycle
import kotlinx.coroutines.delay
import persona.core.contracts.api.MachineManagement
import persona.core.contracts.api.UsageAccount
import persona.core.designsystem.*
import persona.core.domain.usage.isWarn
import persona.core.domain.usage.liveAccounts
import persona.core.domain.usage.usageAccountDisplay
import java.time.Instant

/** The merged sidebar and Machines use the same subscription snapshot while both are on screen. */
val LocalSidebarUsage = compositionLocalOf<State<List<UsageAccount>>?> { null }

@Composable
fun rememberSidebarUsage(management: MachineManagement?, active: Boolean): State<List<UsageAccount>> {
    val accounts = remember(management) { mutableStateOf(emptyList<UsageAccount>()) }
    val lifecycle = LocalLifecycleOwner.current.lifecycle
    LaunchedEffect(management, active, lifecycle) {
        if (active && management != null) lifecycle.repeatOnLifecycle(Lifecycle.State.RESUMED) {
            pollSubscriptionUsage(management) { accounts.value = it }
        }
    }
    return accounts
}

@Composable
private fun compactResetText(resetsAt: String?, now: Instant): String? = when (val r = resetIn(resetsAt, now)) {
    null -> null
    ResetIn.Due -> stringResource(R.string.machines_usage_due)
    is ResetIn.Minutes -> stringResource(R.string.machines_usage_minutes, r.m)
    is ResetIn.Hours -> stringResource(R.string.machines_usage_hours, r.h)
    is ResetIn.DaysHours -> stringResource(R.string.machines_usage_days_hours, r.d, r.h)
    is ResetIn.Clock -> LocalizedFormats.format(r.at, LocalizedFormats.TIME, currentLocale)
}

@Composable
fun SidebarUsageStrip(
    accounts: List<UsageAccount>,
    now: Instant? = null,
    modifier: Modifier = Modifier,
    onOpenMachines: () -> Unit,
) {
    if (accounts.isEmpty()) return
    val currentNow = now ?: produceState(Instant.now()) {
        while (true) {
            value = Instant.now()
            delay(USAGE_POLL_MILLIS)
        }
    }.value
    val live = remember(accounts, currentNow) { orderedAccounts(liveAccounts(accounts, currentNow)) }
    if (live.isEmpty()) return
    val shape = RoundedCornerShape(Tokens.Radius.card)
    val palette = PersonaTheme.palette
    Column(
        modifier
            .fillMaxWidth()
            .clip(shape)
            .background(palette.surface, shape)
            .border(Tokens.Size.hairline, palette.line, shape)
            .clickable(role = Role.Button, onClick = onOpenMachines)
            .padding(horizontal = Tokens.Space.m, vertical = Tokens.Space.s)
            .testTag("sidebar-usage-card"),
        verticalArrangement = Arrangement.spacedBy(Tokens.Space.s),
    ) {
        for (account in live) {
            val window = fullestWindow(account)
            val used = window?.usedPercent ?: 0.0
            val display = usageAccountDisplay(account)
            val reset = compactResetText(window?.resetsAt, currentNow)
            val meta = listOfNotNull(window?.label?.takeIf(String::isNotBlank), reset).joinToString(" · ")
            Column(Modifier.fillMaxWidth(), verticalArrangement = Arrangement.spacedBy(Tokens.Space.xxs)) {
                Row(
                    Modifier.fillMaxWidth(),
                    verticalAlignment = Alignment.CenterVertically,
                    horizontalArrangement = Arrangement.spacedBy(Tokens.Space.xs),
                ) {
                    Text(
                        display.title,
                        Modifier.weight(1f),
                        style = PersonaTheme.type.caption,
                        color = palette.ink,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                    if (meta.isNotEmpty()) {
                        Text(meta, style = PersonaTheme.type.micro, color = palette.ink3, maxLines = 1)
                    }
                    Text(
                        usagePercent(used),
                        style = PersonaTheme.type.caption,
                        color = if (isWarn(used)) palette.cautionText else palette.ink2,
                        maxLines = 1,
                    )
                }
                display.accountLabel?.let { label ->
                    Text(
                        label,
                        style = PersonaTheme.type.micro,
                        color = palette.ink3,
                        maxLines = 1,
                        overflow = TextOverflow.Ellipsis,
                    )
                }
                JLinearProgress(
                    (used / 100).toFloat(),
                    Modifier.fillMaxWidth(),
                    tone = Tone.Caution.takeIf { isWarn(used) },
                )
            }
        }
    }
}
