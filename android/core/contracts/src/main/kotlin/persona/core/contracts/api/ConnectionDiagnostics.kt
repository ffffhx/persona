package persona.core.contracts.api

import persona.core.contracts.CoreText
import kotlinx.coroutines.flow.StateFlow

data class ConnectionCandidate(
    val url: String, val kind: String, val result: CoreText, val checkedAt: String? = null,
    val probeDurationMillis: Long? = null,
    val sampleCount: Int = 0,
    val measurementNote: CoreText = CoreText.of(CoreText.Key.NotMeasured),
)
data class DeviceConnectionSession(val connectedAt: String, val disconnectedAt: String? = null, val reason: String? = null)

/**
 * Why a connection that had reached the hub ended, as this device saw it. The hub's own record cannot tell these
 * apart: it sees every one the app ends itself as a plain error.
 */
enum class ConnectionDropCause {
    /** The system's current network changed, so the app made the connection again on the new one. */
    NetworkChanged,
    /** The app moved to another address of the hub. */
    AddressChanged,
    /** The app started the connection over for another reason (a wake, a settings change, a request to reconnect). */
    Restarted,
    /** The app heard nothing from the hub for too long and gave the connection up. */
    NoAnswer,
    /** The hub closed the connection. */
    ClosedByHub,
    /** The connection broke underneath: a reset, an end of stream, a failed write. */
    LinkLost,
    Other,
}

/**
 * One ended connection, kept on this device only and only while the app runs. It holds no address, credential or
 * content. [networkTypeChanged] says whether the kind of network (Wi-Fi, cellular, other) differed across a
 * [ConnectionDropCause.NetworkChanged]; it is false for every other cause.
 */
data class ConnectionDrop(
    val at: String, val cause: ConnectionDropCause, val networkTypeChanged: Boolean, val foreground: Boolean,
)

data class ConnectionDiagnostics(
    val currentPath: String? = null,
    val candidates: List<ConnectionCandidate> = emptyList(),
    val fingerprint: String? = null,
    val foregroundHeartbeatSeconds: Int? = null,
    val backgroundHeartbeatSeconds: Int? = null,
    val lastDisconnectReason: String? = null,
    val sessions: List<DeviceConnectionSession> = emptyList(),
    val legacyHub: Boolean = false,
    val heartbeatSeconds: Int? = null,
    val pongTimeoutSeconds: Int? = null,
    val lastReceivedAt: String? = null,
    /** When the connection tries the hub again (ISO instant), while it waits between attempts; null otherwise. */
    val nextRetryAt: String? = null,
    /**
     * Why the latest attempt failed, in the user's words; null once a connection got through. Unlike
     * [lastDisconnectReason] (the raw message settings keep for diagnosis), it never outlives a successful connection.
     */
    val lastAttemptFailure: CoreText? = null,
    val unmeasuredFields: Map<String, CoreText> = emptyMap(),
    /** The latest ended connections since the app started, newest first, at most [MaxDrops]. */
    val drops: List<ConnectionDrop> = emptyList(),
) {
    companion object {
        const val MaxDrops = 20
    }
}

/** Live transport observations; null observations are reported in unmeasuredFields. */
interface ConnectionDiagnosticsSource {
    val diagnostics: StateFlow<ConnectionDiagnostics>
    suspend fun readDiagnostics(): ConnectionDiagnostics
}

/** The authenticated transport supplies diagnostics and schedules the notification on the hub. */
interface SettingsDiagnostics {
    suspend fun read(): ConnectionDiagnostics
    suspend fun reprobe(): ConnectionDiagnostics
    suspend fun scheduleLockScreenTest(delaySeconds: Int = 30)
    suspend fun lockScreenTest(): LockScreenTest? = null
    suspend fun disconnectSummary(): DeviceDisconnectSummary? = null
}

data class LockScreenTest(
    val id: String, val status: String, val dueAt: String,
    val sentAt: String? = null, val receivedAt: String? = null,
    val notificationShown: Boolean? = null,
)

data class DeviceDisconnectSummary(val disconnects: Int, val longestGapSeconds: Double)
