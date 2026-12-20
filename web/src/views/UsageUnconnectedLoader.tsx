// The launcher scan behind usage setup is a chunk of its own (#10082, #10349), shared by the sidebar card and Settings so
// “No quota data connected” always keeps a web entrypoint.
import { useEffect, useState, type ComponentType } from "react";
import type { UnconnectedProvider, UsageAccount } from "../lib/usage-windows";
import type { CompanyQuotaEntry } from "./UsageUnconnected";

let LoadedUnconnected: ComponentType<{
  accounts: UsageAccount[];
  onChange: (next: readonly UnconnectedProvider[]) => void;
  onCompany?: (next: readonly CompanyQuotaEntry[]) => void;
}> | undefined;

export function UsageUnconnectedLoader({ accounts, onChange, onCompany }: {
  accounts: UsageAccount[];
  onChange: (next: readonly UnconnectedProvider[]) => void;
  onCompany?: (next: readonly CompanyQuotaEntry[]) => void;
}) {
  const [, setLoaded] = useState(() => Boolean(LoadedUnconnected));
  useEffect(() => {
    if (LoadedUnconnected) return;
    let active = true;
    void import("./UsageUnconnected").then((m) => {
      LoadedUnconnected = m.UsageUnconnected;
      if (active) setLoaded(true);
    });
    return () => {
      active = false;
    };
  }, []);
  return LoadedUnconnected ? <LoadedUnconnected accounts={accounts} onChange={onChange} onCompany={onCompany} /> : null;
}
