// Top summary band for /health: basic medical info + current optometry prescription + edit dialog & doctor summary copy.
import { useState } from "react";
import { t } from "../../i18n";
import { errorText } from "../../lib/api";
import { Button, cx, Dialog, toast } from "../../ui/atoms";
import { Icon } from "../../ui/icons";
import { Field, inputClass, Tag, textareaClass } from "../../views/assistant/parts";
import { updateHealthProfile, type HealthProfile } from "./health-api";

const BLOOD_TYPES = ["", "A+", "A-", "B+", "B-", "AB+", "AB-", "O+", "O-"] as const;

function parseList(raw: string): string[] {
  return raw
    .split(/[\n,;]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

function joinList(items?: string[]): string {
  return (items ?? []).join(", ");
}

interface ProfileFormState {
  blood_type: string;
  allergies: string;
  drug_contraindications: string;
  chronic_conditions: string;
  od_sph: string;
  od_cyl: string;
  od_axis: string;
  os_sph: string;
  os_cyl: string;
  os_axis: string;
  pd: string;
  exam_date: string;
  clinic: string;
  emergency_notes: string;
}

function toForm(p: HealthProfile): ProfileFormState {
  return {
    blood_type: p.blood_type ?? "",
    allergies: joinList(p.allergies),
    drug_contraindications: joinList(p.drug_contraindications),
    chronic_conditions: joinList(p.chronic_conditions),
    od_sph: p.optometry?.right_eye?.sph ?? "",
    od_cyl: p.optometry?.right_eye?.cyl ?? "",
    od_axis: p.optometry?.right_eye?.axis ?? "",
    os_sph: p.optometry?.left_eye?.sph ?? "",
    os_cyl: p.optometry?.left_eye?.cyl ?? "",
    os_axis: p.optometry?.left_eye?.axis ?? "",
    pd: p.optometry?.pd ?? "",
    exam_date: p.optometry?.exam_date ?? "",
    clinic: p.optometry?.clinic ?? "",
    emergency_notes: p.emergency_notes ?? "",
  };
}

export function HealthProfileCard({
  profile,
  onSaved,
  onCopySummary,
  copying,
}: {
  profile: HealthProfile;
  onSaved: (next: HealthProfile) => void;
  onCopySummary: () => void;
  copying?: boolean;
}) {
  const [editing, setEditing] = useState(false);
  const [form, setForm] = useState<ProfileFormState>(() => toForm(profile));
  const [saving, setSaving] = useState(false);

  const openEdit = () => {
    setForm(toForm(profile));
    setEditing(true);
  };

  const set = <K extends keyof ProfileFormState>(key: K, value: ProfileFormState[K]) => {
    setForm((cur) => ({ ...cur, [key]: value }));
  };

  const save = async () => {
    setSaving(true);
    try {
      const payload: HealthProfile = {
        blood_type: form.blood_type.trim(),
        allergies: parseList(form.allergies),
        drug_contraindications: parseList(form.drug_contraindications),
        chronic_conditions: parseList(form.chronic_conditions),
        optometry: {
          right_eye: { sph: form.od_sph.trim(), cyl: form.od_cyl.trim(), axis: form.od_axis.trim() },
          left_eye: { sph: form.os_sph.trim(), cyl: form.os_cyl.trim(), axis: form.os_axis.trim() },
          pd: form.pd.trim(),
          exam_date: form.exam_date.trim(),
          clinic: form.clinic.trim(),
        },
        emergency_notes: form.emergency_notes.trim(),
      };
      const saved = await updateHealthProfile(payload);
      onSaved(saved);
      setEditing(false);
      toast(t("health.profile_saved"), "ok");
    } catch (e) {
      toast(t("health.save_failed", { error: errorText(e) }), "error");
    } finally {
      setSaving(false);
    }
  };

  const opt = profile.optometry ?? {};
  const hasOpt = Boolean(opt.right_eye?.sph || opt.right_eye?.cyl || opt.right_eye?.axis || opt.left_eye?.sph || opt.left_eye?.cyl || opt.left_eye?.axis || opt.pd);
  const allergies = profile.allergies ?? [];
  const contra = profile.drug_contraindications ?? [];
  const chronic = profile.chronic_conditions ?? [];

  return (
    <section className="rounded-card bg-surface shadow-card" data-testid="health-profile-card">
      <div className="flex flex-wrap items-center justify-between gap-2 border-b border-line px-4 py-3">
        <div className="flex min-w-0 items-center gap-2">
          <span className="flex size-7 shrink-0 items-center justify-center rounded-control bg-accent-tint text-accent-ink">
            <Icon name="person" size={14} />
          </span>
          <div className="min-w-0">
            <h2 className="truncate text-[13.5px] font-semibold text-ink">{t("health.profile_title")}</h2>
            {profile.updated_at && (
              <p className="text-[11px] text-ink-3 tabular-nums">
                {t("health.updated_at", { date: profile.updated_at.slice(0, 10) })}
              </p>
            )}
          </div>
        </div>
        <div className="flex items-center gap-2">
          <Button size="sm" tone="secondary" icon="copy" busy={copying} onClick={onCopySummary} testId="health-copy-summary">
            {t("health.copy_doctor_summary")}
          </Button>
          <Button size="sm" tone="secondary" icon="pencil" onClick={openEdit} testId="health-edit-profile">
            {t("health.edit_profile")}
          </Button>
        </div>
      </div>

      <div className="grid grid-cols-1 gap-4 p-4 sm:grid-cols-2">
        {/* Left: Basic Medical Info */}
        <div className="space-y-3">
          <div className="flex items-center justify-between gap-2">
            <span className="text-[12px] font-medium text-ink-3">{t("health.blood_type")}</span>
            {profile.blood_type ? (
              <Tag tone="accent">{profile.blood_type}</Tag>
            ) : (
              <span className="text-[12px] text-ink-3">{t("health.not_set")}</span>
            )}
          </div>

          <div>
            <p className="mb-1 text-[12px] font-medium text-ink-3">{t("health.allergies")}</p>
            {allergies.length > 0 ? (
              <div className="flex flex-wrap gap-1.5">
                {allergies.map((a) => (
                  <Tag key={a} tone="orange">{a}</Tag>
                ))}
              </div>
            ) : (
              <p className="text-[12px] text-ink-3">{t("health.none_recorded")}</p>
            )}
          </div>

          <div>
            <p className="mb-1 text-[12px] font-medium text-ink-3">{t("health.drug_contraindications")}</p>
            {contra.length > 0 ? (
              <div className="flex flex-wrap gap-1.5">
                {contra.map((c) => (
                  <span key={c} className="inline-flex h-5 items-center gap-1 rounded-full bg-red-tint px-2 text-[11px] font-medium text-red shadow-hairline">
                    <Icon name="warning" size={11} />
                    {c}
                  </span>
                ))}
              </div>
            ) : (
              <p className="text-[12px] text-ink-3">{t("health.none_recorded")}</p>
            )}
          </div>

          <div>
            <p className="mb-1 text-[12px] font-medium text-ink-3">{t("health.chronic_conditions")}</p>
            {chronic.length > 0 ? (
              <div className="flex flex-wrap gap-1.5">
                {chronic.map((c) => (
                  <Tag key={c} tone="neutral">{c}</Tag>
                ))}
              </div>
            ) : (
              <p className="text-[12px] text-ink-3">{t("health.none_recorded")}</p>
            )}
          </div>

          {profile.emergency_notes && (
            <div className="rounded-control bg-inset px-3 py-2">
              <p className="text-[11px] font-medium text-ink-3">{t("health.emergency_notes")}</p>
              <p className="mt-0.5 whitespace-pre-wrap text-[12px] leading-relaxed text-ink-2">{profile.emergency_notes}</p>
            </div>
          )}
        </div>

        {/* Right: Current Optometry Prescription */}
        <div className="flex flex-col rounded-control bg-inset p-3.5">
          <div className="mb-2.5 flex items-center justify-between gap-2">
            <div className="flex shrink-0 items-center gap-1.5 whitespace-nowrap text-[12.5px] font-semibold text-ink">
              <Icon name="eye" size={14} className="shrink-0 text-accent-ink" />
              {t("health.optometry_title")}
            </div>
            {(opt.exam_date || opt.clinic) && (
              <span className="min-w-0 truncate text-[11px] text-ink-3 tabular-nums">
                {[opt.exam_date, opt.clinic].filter(Boolean).join(" · ")}
              </span>
            )}
          </div>

          {hasOpt ? (
            <div className="space-y-2">
              <div className="overflow-x-auto">
                <table className="w-full text-left text-[12px] tabular-nums">
                  <thead>
                    <tr className="border-b border-line text-[11px] text-ink-3">
                      <th className="py-1 pr-2 font-medium">{t("health.eye")}</th>
                      <th className="px-2 py-1 text-right font-medium">{t("health.opt_sph")}</th>
                      <th className="px-2 py-1 text-right font-medium">{t("health.opt_cyl")}</th>
                      <th className="py-1 pl-2 text-right font-medium">{t("health.opt_axis")}</th>
                    </tr>
                  </thead>
                  <tbody className="divide-y divide-line text-ink">
                    <tr>
                      <td className="py-1.5 pr-2 font-medium text-ink-2">{t("health.opt_od")}</td>
                      <td className="px-2 py-1.5 text-right font-medium">{opt.right_eye?.sph || "—"}</td>
                      <td className="px-2 py-1.5 text-right">{opt.right_eye?.cyl || "—"}</td>
                      <td className="py-1.5 pl-2 text-right">{opt.right_eye?.axis || "—"}</td>
                    </tr>
                    <tr>
                      <td className="py-1.5 pr-2 font-medium text-ink-2">{t("health.opt_os")}</td>
                      <td className="px-2 py-1.5 text-right font-medium">{opt.left_eye?.sph || "—"}</td>
                      <td className="px-2 py-1.5 text-right">{opt.left_eye?.cyl || "—"}</td>
                      <td className="py-1.5 pl-2 text-right">{opt.left_eye?.axis || "—"}</td>
                    </tr>
                  </tbody>
                </table>
              </div>
              {opt.pd && (
                <div className="flex items-center justify-between border-t border-line pt-2 text-[12px]">
                  <span className="text-ink-3">{t("health.opt_pd")}</span>
                  <span className="font-medium text-ink tabular-nums">{opt.pd}</span>
                </div>
              )}
            </div>
          ) : (
            <div className="flex flex-1 flex-col items-center justify-center py-6 text-center">
              <p className="text-[12px] text-ink-3">{t("health.optometry_empty")}</p>
            </div>
          )}
        </div>
      </div>

      <Dialog
        open={editing}
        onClose={() => setEditing(false)}
        title={t("health.edit_profile")}
        width={560}
        footer={
          <>
            <Button tone="quiet" onClick={() => setEditing(false)}>{t("common.cancel")}</Button>
            <Button tone="primary" busy={saving} onClick={() => void save()} testId="health-profile-save">
              {t("health.save")}
            </Button>
          </>
        }
      >
        <div className="space-y-3.5">
          <div className="grid grid-cols-1 gap-3 sm:grid-cols-2">
            <Field label={t("health.blood_type")}>
              <select
                value={BLOOD_TYPES.includes(form.blood_type as (typeof BLOOD_TYPES)[number]) ? form.blood_type : ""}
                onChange={(e) => set("blood_type", e.target.value)}
                aria-label={t("health.blood_type")}
                className={inputClass}
              >
                <option value="">{t("health.not_set")}</option>
                {BLOOD_TYPES.filter(Boolean).map((bt) => (
                  <option key={bt} value={bt}>{bt}</option>
                ))}
              </select>
            </Field>
            <Field label={t("health.opt_pd")}>
              <input
                value={form.pd}
                onChange={(e) => set("pd", e.target.value)}
                placeholder="63 mm"
                aria-label={t("health.opt_pd")}
                className={inputClass}
              />
            </Field>
          </div>

          <Field label={t("health.allergies")} note={t("health.list_hint")}>
            <input
              value={form.allergies}
              onChange={(e) => set("allergies", e.target.value)}
              aria-label={t("health.allergies")}
              className={inputClass}
            />
          </Field>

          <Field label={t("health.drug_contraindications")} note={t("health.list_hint")}>
            <input
              value={form.drug_contraindications}
              onChange={(e) => set("drug_contraindications", e.target.value)}
              aria-label={t("health.drug_contraindications")}
              className={inputClass}
            />
          </Field>

          <Field label={t("health.chronic_conditions")} note={t("health.list_hint")}>
            <input
              value={form.chronic_conditions}
              onChange={(e) => set("chronic_conditions", e.target.value)}
              aria-label={t("health.chronic_conditions")}
              className={inputClass}
            />
          </Field>

          <div className="rounded-control bg-inset p-3 space-y-2.5">
            <p className="text-[12px] font-semibold text-ink">{t("health.optometry_title")}</p>
            <div>
              <p className="mb-1 text-[11.5px] font-medium text-ink-2">{t("health.opt_od")}</p>
              <div className="grid grid-cols-3 gap-2">
                <input value={form.od_sph} onChange={(e) => set("od_sph", e.target.value)} placeholder={t("health.opt_sph")} aria-label={`${t("health.opt_od")} ${t("health.opt_sph")}`} className={cx(inputClass, "tabular-nums")} />
                <input value={form.od_cyl} onChange={(e) => set("od_cyl", e.target.value)} placeholder={t("health.opt_cyl")} aria-label={`${t("health.opt_od")} ${t("health.opt_cyl")}`} className={cx(inputClass, "tabular-nums")} />
                <input value={form.od_axis} onChange={(e) => set("od_axis", e.target.value)} placeholder={t("health.opt_axis")} aria-label={`${t("health.opt_od")} ${t("health.opt_axis")}`} className={cx(inputClass, "tabular-nums")} />
              </div>
            </div>
            <div>
              <p className="mb-1 text-[11.5px] font-medium text-ink-2">{t("health.opt_os")}</p>
              <div className="grid grid-cols-3 gap-2">
                <input value={form.os_sph} onChange={(e) => set("os_sph", e.target.value)} placeholder={t("health.opt_sph")} aria-label={`${t("health.opt_os")} ${t("health.opt_sph")}`} className={cx(inputClass, "tabular-nums")} />
                <input value={form.os_cyl} onChange={(e) => set("os_cyl", e.target.value)} placeholder={t("health.opt_cyl")} aria-label={`${t("health.opt_os")} ${t("health.opt_cyl")}`} className={cx(inputClass, "tabular-nums")} />
                <input value={form.os_axis} onChange={(e) => set("os_axis", e.target.value)} placeholder={t("health.opt_axis")} aria-label={`${t("health.opt_os")} ${t("health.opt_axis")}`} className={cx(inputClass, "tabular-nums")} />
              </div>
            </div>
            <div className="grid grid-cols-1 gap-2 sm:grid-cols-2">
              <Field label={t("health.opt_exam_date")}>
                <input type="date" value={form.exam_date} onChange={(e) => set("exam_date", e.target.value)} aria-label={t("health.opt_exam_date")} className={inputClass} />
              </Field>
              <Field label={t("health.opt_clinic")}>
                <input value={form.clinic} onChange={(e) => set("clinic", e.target.value)} aria-label={t("health.opt_clinic")} className={inputClass} />
              </Field>
            </div>
          </div>

          <Field label={t("health.emergency_notes")}>
            <textarea
              rows={2}
              value={form.emergency_notes}
              onChange={(e) => set("emergency_notes", e.target.value)}
              aria-label={t("health.emergency_notes")}
              className={textareaClass}
            />
          </Field>
        </div>
      </Dialog>
    </section>
  );
}
