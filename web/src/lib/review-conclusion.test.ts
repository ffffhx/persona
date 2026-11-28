import { describe, expect, it } from "vitest";
import { extractReviewConclusion, isBoilerplateConclusion } from "./review-conclusion";
import type { FeedItem } from "./feed";
import type { Todo } from "./todos";

const NOW = "2026-11-27T12:00:00Z";
const baseTodo = (patch: Partial<Todo> = {}): Todo => ({
  id: "todo_herdr",
  title: "Herdr 看不到 Persona 启动",
  created_at: NOW,
  updated_at: NOW,
  origin: "conv_main",
  ...patch,
});

describe("extractReviewConclusion", () => {
  it("recognizes generic deployed/done status headers and server status phrases as boilerplate", () => {
    for (const s of [
      "",
      "✅ 做完了：已部署，按下面验收",
      "做完了：已部署，按下面验收",
      "验收通过",
      "已部署",
      "已验收，标为已验证",
      "✅ 这一轮做完",
      "🏁 已完成",
      "✅ Done: deployed, check it below",
      "Checked: marked verified",
      "✅ 完了：デプロイ済み。下の手順で確認してください",
      "確認済み：検証済みにしました",
    ]) {
      expect(isBoilerplateConclusion(s), s).toBe(true);
    }
    expect(isBoilerplateConclusion("✅ 做完了：已修复启动检测并验证")).toBe(false);
    expect(isBoilerplateConclusion("⛔ 做不了：对方接口不对外开放")).toBe(false);
  });

  it("extracts conclusion summary, evidence metrics, caveats, and PR/report/conversation links from existing Todo fields", () => {
    const todo = baseTodo({
      pr_url: "https://github.com/nwverse/persona/pull/901",
      agents: [{ machine_id: "mac-1", session_id: "sess-1", linked_at: NOW, released_at: NOW, title: "Fix Herdr detection" }],
      supervision: {
        supervisor: "conv_main",
        state: "accepted",
        done_when: ["修复探测路径", "单测全绿", "灰度弹窗验证"],
        criteria: [
          { criterion: "修复探测路径", state: "met", evidence: "补齐 ~/.herdr 运行时探测，详情见 [诊断报告](https://docs.example.com/reports/herdr.html)" },
          { criterion: "单测全绿", state: "met", evidence: "vitest 42/42 pass" },
          { criterion: "灰度弹窗验证", state: "not_met", evidence: "需本机重开 Herdr 确认" },
        ],
        reviews: [{
          at: NOW,
          verdict: "accepted",
          note: "已修复 Herdr 无法识别 Persona 启动的问题，补齐了进程探测与端口匹配。",
        }],
      },
    });
    const res = extractReviewConclusion({
      todo,
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(res.empty).toBe(false);
    expect(res.lines.some((l) => l.kind === "summary" && l.text.includes("已修复 Herdr 无法识别 Persona 启动的问题"))).toBe(true);
    expect(res.lines.some((l) => l.kind === "evidence" && l.text.includes("2/3") && l.text.includes("vitest 42/42 pass"))).toBe(true);
    expect(res.lines.some((l) => l.kind === "caveat" && l.text.includes("灰度弹窗验证") && l.text.includes("需本机重开 Herdr 确认"))).toBe(true);
    expect(res.links).toEqual([
      expect.objectContaining({ kind: "pr", label: "PR #901", url: "https://github.com/nwverse/persona/pull/901" }),
      expect.objectContaining({ kind: "report", label: "诊断报告", url: "https://docs.example.com/reports/herdr.html" }),
      expect.objectContaining({ kind: "conversation", label: "对话", conversation: { kind: "agent", mid: "mac-1", sid: "sess-1" } }),
    ]);
  });

  it("falls back to supervision.progress and feed receipt when review.note is missing", () => {
    const fromProgress = extractReviewConclusion({
      todo: baseTodo({
        supervision: {
          supervisor: "conv_main",
          state: "pending_review",
          progress: { kind: "done", text: "补了 3 条边界测试，编译与单测均通过", at: NOW },
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(fromProgress.empty).toBe(false);
    expect(fromProgress.oneLine).toContain("补了 3 条边界测试");

    const feed: FeedItem[] = [
      { id: "f1", conversation: "conv_main", at: NOW, kind: "receipt", ref: "todo_herdr", body: { summary: "回流总结：已上线并完成冒烟", pr: "https://github.com/org/repo/pull/55" } },
    ];
    const fromFeed = extractReviewConclusion({
      todo: baseTodo(),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
      feed,
    });
    expect(fromFeed.empty).toBe(false);
    expect(fromFeed.oneLine).toBe("回流总结：已上线并完成冒烟");
    expect(fromFeed.links.some((l) => l.kind === "pr" && l.label === "PR #55")).toBe(true);
  });

  it("marks long multi-line or long single-paragraph conclusions as collapsible with a bounded preview", () => {
    const longMultiLine = extractReviewConclusion({
      todo: baseTodo({
        supervision: {
          supervisor: "conv_main",
          state: "accepted",
          reviews: [{
            at: NOW,
            verdict: "accepted",
            note: [
              "第一行：修复了 Herdr 启动识别问题",
              "第二行：补充了进程与 socket 双重检测",
              "第三行：更新了前端状态展示和缓存刷新",
              "第四行：新增 12 条单元测试覆盖边界情况",
              "第五行：完整日志已归档到发布说明",
            ].join("\n"),
          }],
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(longMultiLine.collapsible).toBe(true);
    expect(longMultiLine.previewLines.length).toBeLessThanOrEqual(3);
    expect(longMultiLine.lines.length).toBe(5);

    const longParagraph = extractReviewConclusion({
      todo: baseTodo({
        supervision: {
          supervisor: "conv_main",
          state: "accepted",
          reviews: [{
            at: NOW,
            verdict: "accepted",
            note: "已完成全链路排查与修复：".repeat(20),
          }],
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(longParagraph.collapsible).toBe(true);
    expect(longParagraph.previewLines[0].text.endsWith("…")).toBe(true);
    expect(longParagraph.lines[0].text.length).toBeGreaterThan(longParagraph.previewLines[0].text.length);
  });

  it("returns empty=true when only boilerplate verdict and bare criteria count exist", () => {
    const res = extractReviewConclusion({
      todo: baseTodo({
        done_reason: "验收通过",
        supervision: {
          supervisor: "conv_main",
          state: "accepted",
          done_when: ["项 1", "项 2", "项 3", "项 4", "项 5"],
          criteria: [
            { criterion: "项 1", state: "met" },
            { criterion: "项 2", state: "met" },
            { criterion: "项 3", state: "met" },
            { criterion: "项 4", state: "met" },
            { criterion: "项 5", state: "met" },
          ],
          reviews: [{ at: NOW, verdict: "accepted", note: "" }],
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(res.empty).toBe(true);
    expect(res.lines).toEqual([]);
  });

  it("tolerates missing/legacy fields and rejects non-http URLs", () => {
    const legacy = extractReviewConclusion({
      todo: {
        id: "todo_old",
        title: "历史已验收任务",
        done_at: NOW,
        created_at: NOW,
        updated_at: NOW,
        pr_url: "javascript:alert(1)",
      } as Todo,
      row: { verdict: undefined, detail: undefined, link: "file:///etc/passwd" },
    });
    expect(legacy.empty).toBe(true);
    expect(legacy.links).toEqual([]);
  });

  // P1-1 regression probes
  it("filters supervision chatter from feed review items instead of leaking it as conclusion", () => {
    const chatter = "督办：已验收，验收标准 3 条全部满足";
    const feed: FeedItem[] = [
      { id: "rev1", conversation: "conv_main", at: NOW, kind: "review", ref: "todo_herdr", body: { verdict: "accepted", note: chatter } },
    ];
    const res = extractReviewConclusion({
      todo: baseTodo({
        supervision: { supervisor: "conv_main", state: "accepted", reviews: [{ at: NOW, verdict: "accepted", note: chatter }] },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
      feed,
    });
    expect(res.empty).toBe(true);
    expect(res.lines).toEqual([]);
  });

  it("never lets stale rework/parked reviews override a newer pending_review conclusion", () => {
    const res = extractReviewConclusion({
      todo: baseTodo({
        supervision: {
          supervisor: "conv_main",
          state: "pending_review",
          reviews: [{ at: "2026-11-27T10:00:00Z", verdict: "rework", round: 1, note: "第 1 轮缺少边界单测，打回重做" }],
          progress: { kind: "done", text: "已补齐 12 条单测并全绿", at: NOW },
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
      feed: [
        { id: "r1", conversation: "conv_main", at: "2026-11-27T10:00:00Z", kind: "review", ref: "todo_herdr", body: { verdict: "rework", note: "第 1 轮缺少边界单测，打回重做" } },
      ],
    });
    expect(res.empty).toBe(false);
    expect(res.lines.map((l) => l.text)).toEqual(["已补齐 12 条单测并全绿"]);
  });

  it("ignores interrupted/error receipts, non-done checks, mid-run questions/progress, and pre-reopen reviews", () => {
    const interruptedFeed: FeedItem[] = [
      { id: "rc1", conversation: "conv_main", at: NOW, kind: "receipt", ref: "todo_herdr", body: { state: "interrupted", summary: "HTTP 529 overloaded_error" } },
      { id: "rc2", conversation: "conv_main", at: NOW, kind: "receipt", ref: "todo_herdr", body: { state: "done", summary: "API Error: 529 overloaded" } },
      { id: "rp1", conversation: "conv_main", at: NOW, kind: "report", ref: "todo_herdr", body: { kind: "question", text: "请问端口选 8080 还是 3000？" } },
    ];
    const res = extractReviewConclusion({
      todo: baseTodo({
        check: { verdict: "unsure", reason: "看不出做没做完", at: NOW },
        supervision: {
          supervisor: "conv_main",
          state: "pending_review",
          progress: { kind: "question", text: "请问端口选 8080 还是 3000？", at: NOW },
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
      feed: interruptedFeed,
    });
    expect(res.empty).toBe(true);
    expect(res.lines).toEqual([]);

    // Pre-reopen accepted review must not bleed into a reopened task
    const reopened = extractReviewConclusion({
      todo: baseTodo({
        reopened_at: "2026-11-27T11:00:00Z",
        check: { verdict: "done", reason: "旧轮次通过", at: "2026-11-27T09:00:00Z" },
        supervision: {
          supervisor: "conv_main",
          state: "accepted",
          reviews: [{ at: "2026-11-27T09:00:00Z", verdict: "accepted", note: "旧轮次结论" }],
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(reopened.empty).toBe(true);
  });

  // P1-2 regression probes
  it("marks a 115-char Chinese single-line conclusion collapsible and preserves caveats under a 150-char summary", () => {
    const cjk115 = "已完成待验收卡内联结论展示改造并补齐三语文案与单元测试覆盖验证逻辑".repeat(4).slice(0, 115);
    const medium = extractReviewConclusion({
      todo: baseTodo({
        supervision: { supervisor: "conv_main", state: "accepted", reviews: [{ at: NOW, verdict: "accepted", note: cjk115 }] },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(medium.collapsible).toBe(true);
    expect(medium.previewLines).toHaveLength(1);
    expect(medium.previewLines[0].text.endsWith("…")).toBe(true);
    expect(medium.lines[0].text).toBe(cjk115);

    const cjk150 = "已修复探测路径并补齐缓存刷新和前后端协议兼容处理逻辑确保重启不丢状态".repeat(5).slice(0, 150);
    const withCaveat = extractReviewConclusion({
      todo: baseTodo({
        supervision: {
          supervisor: "conv_main",
          state: "accepted",
          done_when: ["核心修复", "本机弹窗确认"],
          criteria: [
            { criterion: "核心修复", state: "met" },
            { criterion: "本机弹窗确认", state: "not_met", evidence: "需本机重开 Herdr 确认" },
          ],
          reviews: [{ at: NOW, verdict: "accepted", note: cjk150 }],
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(withCaveat.collapsible).toBe(true);
    expect(withCaveat.previewLines.some((l) => l.kind === "caveat")).toBe(true);
    expect(withCaveat.previewLines.find((l) => l.kind === "caveat")?.text).toContain("需本机重开 Herdr 确认");
  });

  // Round-2 P1-1 Traps A1, A2, B, C and P2-2 Trap D inverse regression tests
  it("Trap A1 & A2: never resurrects a rejected round-1 receipt or report after rework without reopened_at", () => {
    const trapA1 = extractReviewConclusion({
      todo: baseTodo({
        supervision: {
          supervisor: "conv_main",
          state: "pending_review",
          reviews: [{ at: "2026-11-27T10:00:00Z", verdict: "rework", round: 1, note: "第 1 轮缺少单测" }],
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
      feed: [
        { id: "rc1", conversation: "conv_main", at: "2026-11-27T09:30:00Z", kind: "receipt", ref: "todo_herdr", body: { state: "done", summary: "第 1 轮（已被打回）的旧回执总结" } },
        { id: "rv1", conversation: "conv_main", at: "2026-11-27T10:00:00Z", kind: "review", ref: "todo_herdr", body: { verdict: "rework", note: "第 1 轮缺少单测" } },
        { id: "rc2", conversation: "conv_main", at: "2026-11-27T11:30:00Z", kind: "receipt", ref: "todo_herdr", body: { state: "interrupted", summary: "HTTP 529 overloaded_error" } },
      ],
    });
    expect(trapA1.empty).toBe(true);
    expect(trapA1.lines).toEqual([]);

    const trapA2 = extractReviewConclusion({
      todo: baseTodo({
        supervision: {
          supervisor: "conv_main",
          state: "pending_review",
          reviews: [{ at: "2026-11-27T10:00:00Z", verdict: "rework", round: 1, note: "第 1 轮缺少单测" }],
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
      feed: [
        { id: "rp1", conversation: "conv_main", at: "2026-11-27T09:30:00Z", kind: "report", ref: "todo_herdr", body: { kind: "done", text: "第 1 轮（已被打回）的旧 done 汇报" } },
        { id: "rv1", conversation: "conv_main", at: "2026-11-27T10:00:00Z", kind: "review", ref: "todo_herdr", body: { verdict: "rework", note: "第 1 轮缺少单测" } },
        { id: "rp2", conversation: "conv_main", at: "2026-11-27T11:30:00Z", kind: "report", ref: "todo_herdr", body: { kind: "question", text: "第 2 轮提问：用哪个分支？" } },
      ],
    });
    expect(trapA2.empty).toBe(true);
    expect(trapA2.lines).toEqual([]);
  });

  it("Trap B: blocks stale accepted review feed when supervision state is needs_user", () => {
    const trapB = extractReviewConclusion({
      todo: baseTodo({
        supervision: {
          supervisor: "conv_main",
          state: "needs_user",
          reviews: [
            { at: "2026-11-27T09:00:00Z", verdict: "accepted", note: "第 1 轮已通过的旧结论" },
            { at: "2026-11-27T11:00:00Z", verdict: "needs_user", reason: "需要确认上线窗口" },
          ],
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
      feed: [
        { id: "rv1", conversation: "conv_main", at: "2026-11-27T09:00:00Z", kind: "review", ref: "todo_herdr", body: { verdict: "accepted", note: "第 1 轮已通过的旧结论" } },
        { id: "rv2", conversation: "conv_main", at: "2026-11-27T11:00:00Z", kind: "review", ref: "todo_herdr", body: { verdict: "needs_user", note: "需要确认上线窗口" } },
      ],
    });
    expect(trapB.empty).toBe(true);
    expect(trapB.lines).toEqual([]);
  });

  it("Trap C & D: rejects API errors in row.detail and stale pre-reopen criteria/brief.result", () => {
    const trapC = extractReviewConclusion({
      todo: baseTodo({ supervision: { supervisor: "conv_main", state: "pending_review" } }),
      row: { verdict: "✅ 做完了：已部署，按下面验收", detail: "API Error: 529 overloaded_error" },
    });
    expect(trapC.empty).toBe(true);
    expect(trapC.lines).toEqual([]);

    const trapD = extractReviewConclusion({
      todo: baseTodo({
        reopened_at: "2026-11-27T11:00:00Z",
        supervision: {
          supervisor: "conv_main",
          state: "pending_review",
          done_when: ["核心修复", "本机复核"],
          criteria: [
            { criterion: "核心修复", state: "met", evidence: "旧轮次单测通过", at: "2026-11-27T09:00:00Z" },
            { criterion: "本机复核", state: "not_met", evidence: "旧轮次遗留项", at: "2026-11-27T09:00:00Z" },
          ],
        },
        brief: {
          id: "b1",
          created_at: "2026-11-27T08:00:00Z",
          started_by: "owner",
          goal: "修复启动",
          result: {
            at: "2026-11-27T09:00:00Z",
            todo_id: "todo_herdr",
            criteria: [{ criterion: "核心修复", state: "met", evidence: "旧轮次结果" }],
          },
        },
      }),
      row: { verdict: "✅ 做完了：已部署，按下面验收" },
    });
    expect(trapD.empty).toBe(true);
    expect(trapD.lines).toEqual([]);
  });
});
