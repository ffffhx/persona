// Settings › General › Health: hub-wide toggle for showing the Health tab in sidebar navigation.
import { t } from "../../i18n";
import { ApiError, errorText } from "../../lib/api";
import { setHealthEnabled, useHealthSetting } from "../../lib/workspace-board-setting";
import { Spinner, toast } from "../../ui/atoms";
import { Group, Row, RowFailed, Switch } from "./SettingsParts";

export function HealthGroup() {
  const health = useHealthSetting();
  const toggle = (on: boolean) => void setHealthEnabled(on).catch((e) => toast(errorText(e), "error"));
  const missing = health.error instanceof ApiError && health.error.status === 404;
  const readonly = health.enabled !== null && !health.canWrite && !health.error;
  return (
    <Group title={t("health.title")} anchor="health-group">
      {health.enabled === null && health.error ? (
        <RowFailed text={t("health.setting_failed", { error: errorText(health.error) })} retry={t("health.retry")} onRetry={() => void health.retry()} />
      ) : (
        <Row
          anchor="health-tab"
          label={t("health.setting_label")}
          hint={missing ? t("health.setting_unsupported") : readonly ? t("health.setting_readonly") : t("health.setting_hint")}
          wrapHint
        >
          {health.enabled === null ? (
            <Spinner />
          ) : missing ? undefined : (
            <Switch on={health.enabled} onChange={toggle} disabled={readonly} label={t("health.setting_label")} />
          )}
        </Row>
      )}
    </Group>
  );
}
