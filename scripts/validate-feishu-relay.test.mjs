import assert from 'node:assert/strict'
import { test } from 'node:test'
import { validateFeishuRelayPayload } from './validate-feishu-relay.mjs'

test('Layer 3: rejects raw [larkx-realtime], local media paths, and open investigation prompts to Main', () => {
  const rawBatch = validateFeishuRelayPayload(
    '[larkx-realtime] Example Project Group (chat_id=7000000000000000001)\n- Alice: please check this issue',
  )
  assert.equal(rawBatch.ok, false)
  assert.ok(rawBatch.violations.some((v) => v.code === 'raw_larkx_realtime'))
  assert.ok(rawBatch.violations.some((v) => v.code === 'missing_or_invalid_relay_type'))

  const mediaLeak = validateFeishuRelayPayload(
    'RELAY_TYPE: L3_DECISION_NEEDED\nScreenshots compared (local /home/example/.gemini/antigravity-cli/brain/11112222-3333-4444-8555-666677778888/.system_generated/steps/1512/media_0.jpg)',
  )
  assert.equal(mediaLeak.ok, false)
  assert.ok(mediaLeak.violations.some((v) => v.code === 'local_media_path'))

  const openAsk = validateFeishuRelayPayload(
    'RELAY_TYPE: COMPLETED_SUMMARY\nACTION_IN_MAIN: NONE\n如前端也负责对原因数组做拼接，请主对话顺带留意前端有无拼接标点冗余逻辑。',
  )
  assert.equal(openAsk.ok, false)
  assert.ok(openAsk.violations.some((v) => v.code === 'open_investigation_request'))

  const missingNoAction = validateFeishuRelayPayload(
    'RELAY_TYPE: COMPLETED_SUMMARY\n已派 Agent 查完并在「要你处理」建好回复草稿。',
  )
  assert.equal(missingNoAction.ok, false)
  assert.ok(missingNoAction.violations.some((v) => v.code === 'missing_no_action_marker'))
})

test('Layer 3: accepts decoupled terminal-state relays (L3_DECISION_NEEDED, COMPLETED_SUMMARY, P0_BLOCKER)', () => {
  const completed = validateFeishuRelayPayload(
    'RELAY_TYPE: COMPLETED_SUMMARY\nACTION_IN_MAIN: NONE\n已查证群内问题（归属历史缺陷单 #10001），后台已在「要你处理」建好群回复草稿，等待确认。',
  )
  assert.equal(completed.ok, true)
  assert.equal(completed.relayType, 'COMPLETED_SUMMARY')

  const l3 = validateFeishuRelayPayload(
    'RELAY_TYPE: L3_DECISION_NEEDED\n后台 Agent 已查完源码与历史单据，产品侧对「返回/取消」按钮口径有分歧：选项1 保留双按钮（推荐）；选项2 仅保留取消。请主对话弹 ask_user 请用户拍板。',
  )
  assert.equal(l3.ok, true)
  assert.equal(l3.relayType, 'L3_DECISION_NEEDED')

  const p0 = validateFeishuRelayPayload(
    'RELAY_TYPE: P0_BLOCKER\n线上提交接口持续 500（已查日志与后端确认），已同步发 notify_user。',
  )
  assert.equal(p0.ok, true)
  assert.equal(p0.relayType, 'P0_BLOCKER')
})
