// Only the add-computer dialog needs the platform instructions.
import type { ComputerCodeReply } from "./add-computer";

/** How to build and install Persona Link on a Mac until there is a download (docs/assistant/onboarding.md decision 1). */
export const PERSONA_LINK_INSTALL_DOC = "https://github.com/ffffhx/persona/blob/main/docs/operations/persona-link-install.md";

/** How to install persona-link on a headless Linux when the hub has no install script (docs/operations/link.md "Linux (headless)"). */
export const LINK_LINUX_DOC = "https://github.com/ffffhx/persona/blob/main/docs/operations/link.md#linux-headless";

/** The line that pairs an installed persona-link; the reply's own when the hub gave one. */
export function pairCommand(reply: Pick<ComputerCodeReply, "pair_url" | "command">): string {
  return reply.command || `persona-link pair ${quoted(reply.pair_url)}`;
}

/** What a Linux computer runs: the one line that installs and pairs, or only the pairing when the hub has no site. */
export function linuxCommand(reply: Pick<ComputerCodeReply, "pair_url" | "command" | "install">): { line: string; installs: boolean } {
  const line = reply.install?.linux;
  return line ? { line, installs: true } : { line: pairCommand(reply), installs: false };
}

/** Keep the pairing secret out of PowerShell history and process arguments. */
export const WINDOWS_INSTALLER = "https://github.com/ffffhx/persona/releases/latest/download/install-windows.ps1";
export const WINDOWS_INSTALL_COMMAND = "powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\\install-windows.ps1";

// A pairing link in single quotes for sh and PowerShell; it has none of its own (it is URL-encoded).
function quoted(s: string): string {
  return `'${s.replace(/'/g, "%27")}'`;
}
