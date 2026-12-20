// Lightweight pure SVG trend chart + historical comparison table for checkup metrics.
import { useEffect, useState } from "react";
import { t } from "../../i18n";
import { Tag } from "../../views/assistant/parts";
import { formatRefRange, metricStatusOf, type MetricSeries, type MetricStatus } from "./health-api";

export function metricStatusLabel(status: MetricStatus): string {
  switch (status) {
    case "high": return t("health.status_high");
    case "low": return t("health.status_low");
    case "abnormal": return t("health.status_abnormal");
    default: return t("health.status_normal");
  }
}

export function metricStatusTone(status: MetricStatus): "green" | "red" | "orange" {
  if (status === "high") return "red";
  if (status === "low" || status === "abnormal") return "orange";
  return "green";
}

function pointColor(status: MetricStatus): string {
  if (status === "high") return "var(--red)";
  if (status === "low" || status === "abnormal") return "var(--orange)";
  return "var(--green)";
}

function shortDate(d: string): string {
  return d.length >= 10 ? d.slice(0, 10) : d;
}

export function HealthTrendChart({ series }: { series: MetricSeries }) {
  const pts = series.points;
  const [activeIdx, setActiveIdx] = useState(Math.max(0, pts.length - 1));

  useEffect(() => {
    setActiveIdx(Math.max(0, pts.length - 1));
  }, [series.name, pts.length]);

  if (!pts.length) return null;

  const selected = pts[Math.min(activeIdx, pts.length - 1)]!;
  const selectedStatus = metricStatusOf(selected);

  // Chart coordinate geometry
  const W = 600;
  const H = 220;
  const padL = 54;
  const padR = 24;
  const padT = 28;
  const padB = 34;
  const plotW = W - padL - padR;
  const plotH = H - padT - padB;
  const innerPadX = 22;
  const innerW = Math.max(1, plotW - innerPadX * 2);

  const nums = pts.map((p) => p.value);
  if (typeof series.ref_min === "number" && Number.isFinite(series.ref_min)) nums.push(series.ref_min);
  if (typeof series.ref_max === "number" && Number.isFinite(series.ref_max)) nums.push(series.ref_max);
  let minY = Math.min(...nums);
  let maxY = Math.max(...nums);
  if (minY === maxY) {
    const pad = Math.abs(minY) * 0.2 || 1;
    minY -= pad;
    maxY += pad;
  } else {
    const span = maxY - minY;
    minY -= span * 0.14;
    maxY += span * 0.14;
  }

  const xOf = (i: number) => (pts.length === 1 ? padL + plotW / 2 : padL + innerPadX + (i / (pts.length - 1)) * innerW);
  const yOf = (v: number) => padT + ((maxY - v) / (maxY - minY)) * plotH;

  const ticks = [0, 0.25, 0.5, 0.75, 1].map((frac) => {
    const val = maxY - frac * (maxY - minY);
    return { y: padT + frac * plotH, label: Number.isInteger(val) ? String(val) : val.toFixed(1) };
  });

  const hasMin = typeof series.ref_min === "number" && Number.isFinite(series.ref_min);
  const hasMax = typeof series.ref_max === "number" && Number.isFinite(series.ref_max);
  const bandTop = hasMax ? Math.max(padT, Math.min(padT + plotH, yOf(series.ref_max!))) : padT;
  const bandBottom = hasMin ? Math.max(padT, Math.min(padT + plotH, yOf(series.ref_min!))) : padT + plotH;
  const showBand = (hasMin || hasMax) && bandBottom > bandTop;

  const polyline = pts.map((p, i) => `${xOf(i).toFixed(1)},${yOf(p.value).toFixed(1)}`).join(" ");
  const refText = formatRefRange(series);

  return (
    <div className="space-y-3" data-testid="health-trend-chart">
      {/* Selected point readout */}
      <div className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-inset px-3.5 py-2.5">
        <div className="min-w-0">
          <div className="flex flex-wrap items-center gap-2">
            <span className="text-[13.5px] font-semibold text-ink">{series.name}</span>
            <Tag tone={metricStatusTone(selectedStatus)}>{metricStatusLabel(selectedStatus)}</Tag>
          </div>
          <p className="mt-0.5 text-[11.5px] text-ink-3 tabular-nums">
            {t("health.trend_ref_label", { range: refText })}
            {selected.institution ? ` · ${selected.institution}` : ""}
          </p>
        </div>
        <div className="text-right tabular-nums">
          <p className="text-[16px] font-semibold text-ink">
            {selected.value}
            {selected.unit || series.unit ? <span className="ml-1 text-[12px] font-normal text-ink-2">{selected.unit || series.unit}</span> : null}
          </p>
          <p className="text-[11px] text-ink-3">{shortDate(selected.date)}</p>
        </div>
      </div>

      {/* SVG chart */}
      <div className="rounded-control bg-inset px-2 py-2">
        <svg
          viewBox={`0 0 ${W} ${H}`}
          role="img"
          aria-label={t("health.trend_chart_aria", { name: series.name })}
          style={{ width: "100%", height: "auto", display: "block" }}
        >
          {/* Reference range band */}
          {showBand && (
            <>
              <rect
                x={padL}
                y={bandTop}
                width={plotW}
                height={Math.max(1, bandBottom - bandTop)}
                fill="var(--green-tint)"
                rx="4"
              />
              {hasMax && (
                <line
                  x1={padL}
                  y1={bandTop}
                  x2={padL + plotW}
                  y2={bandTop}
                  stroke="var(--green)"
                  strokeWidth="1"
                  strokeDasharray="4 3"
                  opacity="0.55"
                />
              )}
              {hasMin && (
                <line
                  x1={padL}
                  y1={bandBottom}
                  x2={padL + plotW}
                  y2={bandBottom}
                  stroke="var(--green)"
                  strokeWidth="1"
                  strokeDasharray="4 3"
                  opacity="0.55"
                />
              )}
            </>
          )}

          {/* Horizontal gridlines + Y labels */}
          {ticks.map((tk, idx) => (
            <g key={idx}>
              <line x1={padL} y1={tk.y} x2={padL + plotW} y2={tk.y} stroke="var(--line)" strokeWidth="1" strokeDasharray="3 3" />
              <text
                x={padL - 8}
                y={tk.y + 3.5}
                textAnchor="end"
                fill="var(--ink-3)"
                fontSize="10.5"
                style={{ fontVariantNumeric: "tabular-nums" }}
              >
                {tk.label}
              </text>
            </g>
          ))}

          {/* Trend polyline */}
          {pts.length >= 2 && (
            <polyline
              points={polyline}
              fill="none"
              stroke="var(--accent)"
              strokeWidth="2.2"
              strokeLinecap="round"
              strokeLinejoin="round"
            />
          )}

          {/* Data points + labels */}
          {pts.map((p, i) => {
            const cxPos = xOf(i);
            const cyPos = yOf(p.value);
            const st = metricStatusOf(p);
            const isSelected = i === Math.min(activeIdx, pts.length - 1);
            const showXLabel = pts.length <= 7 || i === 0 || i === pts.length - 1 || i % Math.ceil(pts.length / 6) === 0;
            return (
              <g
                key={`${p.date}-${i}`}
                role="button"
                tabIndex={0}
                aria-label={`${shortDate(p.date)}: ${p.value} ${p.unit ?? series.unit ?? ""}`}
                onMouseEnter={() => setActiveIdx(i)}
                onFocus={() => setActiveIdx(i)}
                onClick={() => setActiveIdx(i)}
                style={{ cursor: "pointer" }}
              >
                {isSelected && (
                  <circle cx={cxPos} cy={cyPos} r="10" fill={pointColor(st)} opacity="0.16" />
                )}
                <circle
                  cx={cxPos}
                  cy={cyPos}
                  r={isSelected ? 5.5 : 4.2}
                  fill={pointColor(st)}
                  stroke="var(--surface)"
                  strokeWidth="2"
                />
                <text
                  x={cxPos}
                  y={cyPos - 10}
                  textAnchor="middle"
                  fill={isSelected ? "var(--ink)" : "var(--ink-2)"}
                  fontSize="10.5"
                  fontWeight={isSelected ? "600" : "400"}
                  style={{ fontVariantNumeric: "tabular-nums" }}
                >
                  {p.value}
                </text>
                {showXLabel && (
                  <text
                    x={cxPos}
                    y={H - 10}
                    textAnchor="middle"
                    fill="var(--ink-3)"
                    fontSize="10"
                    style={{ fontVariantNumeric: "tabular-nums" }}
                  >
                    {p.date.length >= 7 ? p.date.slice(0, 7) : p.date}
                  </text>
                )}
              </g>
            );
          })}
        </svg>

        {pts.length === 1 && (
          <p className="mt-1 px-2 pb-1 text-center text-[11.5px] text-ink-3">
            {t("health.trend_single_point")}
          </p>
        )}
      </div>

      {/* Compact historical comparison table */}
      <div className="overflow-x-auto rounded-control border border-line">
        <table className="w-full text-left text-[12px] tabular-nums">
          <thead>
            <tr className="border-b border-line bg-inset text-[11px] text-ink-3">
              <th className="px-3 py-2 font-medium">{t("health.col_date")}</th>
              <th className="px-3 py-2 text-right font-medium">{t("health.col_value")}</th>
              <th className="px-3 py-2 text-right font-medium">{t("health.col_reference")}</th>
              <th className="px-3 py-2 font-medium">{t("health.col_status")}</th>
              <th className="px-3 py-2 font-medium">{t("health.col_institution")}</th>
            </tr>
          </thead>
          <tbody className="divide-y divide-line bg-surface">
            {[...pts].reverse().map((p, idx) => {
              const st = metricStatusOf(p);
              return (
                <tr key={`${p.date}-${idx}`} className="hover:bg-hover">
                  <td className="px-3 py-2 text-ink-2">{shortDate(p.date)}</td>
                  <td className="px-3 py-2 text-right font-medium text-ink">
                    {p.value}
                    {p.unit || series.unit ? <span className="ml-1 text-[11px] font-normal text-ink-3">{p.unit || series.unit}</span> : null}
                  </td>
                  <td className="px-3 py-2 text-right text-ink-3">{formatRefRange(p)}</td>
                  <td className="px-3 py-2">
                    <Tag tone={metricStatusTone(st)}>{metricStatusLabel(st)}</Tag>
                  </td>
                  <td className="px-3 py-2 text-ink-2">{p.institution || "—"}</td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>
    </div>
  );
}
