import assert from 'node:assert/strict'
import { chmodSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { test } from 'node:test'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { startFakeNode } from '../../runtime-sdk/testing/fake-node.js'
import { createAgyRuntime } from '../lib/runtime.js'
import { stepsToItems } from '../lib/map.js'

const FAKE = fileURLToPath(new URL('./fake-acp-stream.mjs', import.meta.url))
const SUBAGENT_RAW = '567458fa-2b8e-4f81-a59f-5411135dd0f4'
const PARENT_RAW = '12001676-e2e2-4b33-bc03-1bf163cd45b1'
const PRO_RAW = '22222222-3333-4444-8555-666666666666'
const TINY_PNG = Buffer.from(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
  'base64',
)
const TINY_JPG = Buffer.from([0xff, 0xd8, 0xff, 0xe0, 0x00, 0x10, 0x4a, 0x46, 0x49, 0x46, 0x00, 0x01, 0xff, 0xd9])

function setupRuntime(t) {
  const dir = mkdtempSync(join(tmpdir(), 'agy-images-'))
  writeFileSync(join(dir, 'updates.jsonl'), '')
  writeFileSync(join(dir, 'calls.jsonl'), '')
  const binary = join(dir, 'agy')
  writeFileSync(binary, `#!/bin/sh\nexec '${process.execPath}' '${FAKE}' '${dir}' "$@"\n`)
  chmodSync(binary, 0o700)
  const ultraBrain = join(dir, '.config/herdr-app/data/antigravity-profiles/ultra/home/.gemini/antigravity-cli/brain')
  const proBrain = join(dir, 'pro-config/brain')
  mkdirSync(ultraBrain, { recursive: true })
  mkdirSync(proBrain, { recursive: true })
  t.after(() => rmSync(dir, { recursive: true, force: true }))
  return { dir, binary, ultraBrain, proBrain }
}

test('GENERIC tool media items bind tool_use_id with nested Item.image schema and USER_INPUT deduplicates attached_images', () => {
  const steps = [
    {
      step_index: 0,
      source: 'SYSTEM',
      type: 'SYSTEM_MESSAGE',
      status: 'DONE',
      created_at: '2026-12-13T15:46:14Z',
      content: 'Generate Scene 3',
    },
    {
      step_index: 1,
      source: 'MODEL',
      type: 'PLANNER_RESPONSE',
      status: 'DONE',
      created_at: '2026-12-13T15:46:14Z',
      tool_calls: [{ name: 'read_file', args: { Path: '/work/char_ref.jpg' } }],
    },
    {
      step_index: 2,
      source: 'MODEL',
      type: 'GENERIC',
      status: 'DONE',
      created_at: '2026-12-13T15:46:16Z',
      content: 'Showing binary file of type image/jpeg',
      media: [{ mime_type: 'image/jpeg', uri: 'file:///brain/sub/step_2_media_0.jpg' }],
    },
    {
      step_index: 3,
      source: 'MODEL',
      type: 'PLANNER_RESPONSE',
      status: 'DONE',
      created_at: '2026-12-13T15:46:16Z',
      tool_calls: [{ name: 'generate_image', args: { ImageName: 'scene_03' } }],
    },
    {
      step_index: 4,
      source: 'MODEL',
      type: 'GENERIC',
      status: 'DONE',
      created_at: '2026-12-13T15:46:24Z',
      content: 'Generated image is saved at /brain/parent/scene_03.jpg.',
      media: [{ mime_type: 'image/jpeg', uri: 'file:///brain/parent/scene_03.jpg' }],
    },
    {
      step_index: 5,
      source: 'USER_EXPLICIT',
      type: 'USER_INPUT',
      status: 'DONE',
      created_at: '2026-12-13T15:47:00Z',
      content: '<USER_REQUEST>\nCheck this\n<attached_images>\n/uploads/a.png\n</attached_images>\n</USER_REQUEST>',
      media: [{ mime_type: 'image/png', uri: '/brain/sub/.user_uploaded/uploaded_1.png' }],
    },
    {
      step_index: 6,
      source: 'USER_EXPLICIT',
      type: 'USER_INPUT',
      status: 'DONE',
      created_at: '2026-12-13T15:47:10Z',
      content: '<USER_REQUEST>\nNative CLI upload\n</USER_REQUEST>',
      media: [{ mime_type: 'image/jpeg', uri: '/brain/sub/.user_uploaded/uploaded_2.jpg' }],
    },
    {
      step_index: 7,
      source: 'USER_EXPLICIT',
      type: 'USER_INPUT',
      status: 'DONE',
      created_at: '2026-12-13T15:47:20Z',
      content: '',
      media: [{ mime_type: 'image/png', uri: '/brain/sub/.user_uploaded/only_img.png' }],
    },
  ]

  const { items } = stepsToItems(steps)
  const toolUses = items.filter((it) => it.kind === 'tool_use')
  const toolImages = items.filter((it) => it.kind === 'image' && it.tool_use_id)
  const userImages = items.filter((it) => it.kind === 'image' && !it.tool_use_id)

  assert.equal(toolUses.length, 2)
  assert.equal(toolImages.length, 2, 'both GENERIC media items must bind to their tool_use_id')
  assert.equal(toolImages[0].tool_use_id, toolUses[0].tool_use_id)
  assert.equal(toolImages[1].tool_use_id, toolUses[1].tool_use_id)
  assert.deepEqual(toolImages[0].image, { mime: 'image/jpeg', data: '', lazy: true })
  assert.deepEqual(toolImages[1].image, { mime: 'image/jpeg', data: '', lazy: true })
  assert.equal(toolImages[0].mime, undefined, 'mime must live inside Item.image, not top level')
  assert.equal(toolImages[0].lazy, undefined, 'lazy must live inside Item.image, not top level')

  // Step 5 has <attached_images> so it must not duplicate; steps 6 and 7 emit user image items.
  assert.equal(userImages.length, 2)
  assert.equal(userImages[0].seq, 7)
  assert.deepEqual(userImages[0].image, { mime: 'image/jpeg', data: '', lazy: true })
  assert.equal(userImages[1].seq, 8)
  assert.deepEqual(userImages[1].image, { mime: 'image/png', data: '', lazy: true })
})

test('session.image serves tool-generated images across subagent/parent brain dirs and user uploads on Ultra and Pro', async (t) => {
  const { dir, binary, ultraBrain, proBrain } = setupRuntime(t)

  // Ultra image-generator subagent reproducing 567458fa / bd2831d7.png
  const subLogs = join(ultraBrain, SUBAGENT_RAW, '.system_generated/logs')
  const subMedia = join(subLogs, 'media')
  const parentDir = join(ultraBrain, PARENT_RAW)
  mkdirSync(subMedia, { recursive: true })
  mkdirSync(parentDir, { recursive: true })

  const refMediaFile = join(subMedia, 'step_2_media_0.jpg')
  const gen1File = join(parentDir, 'scene 03 v1.jpg') // includes spaces to verify file:// percent-decoding
  const gen2File = join(parentDir, 'scene_03_v2.png')
  writeFileSync(refMediaFile, TINY_JPG)
  writeFileSync(gen1File, TINY_JPG)
  writeFileSync(gen2File, TINY_PNG)

  writeFileSync(
    join(subLogs, 'transcript_full.jsonl'),
    [
      { step_index: 0, source: 'SYSTEM', type: 'SYSTEM_MESSAGE', status: 'DONE', created_at: '2026-12-13T15:46:14Z', content: 'Generate Scene 3' },
      { step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-13T15:46:14Z', tool_calls: [{ name: 'read_file', args: { Path: '/work/char_ref.jpg' } }] },
      { step_index: 2, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: '2026-12-13T15:46:16Z', content: 'Showing binary file of type image/jpeg', media: [{ mime_type: 'image/jpeg', uri: pathToFileURL(refMediaFile).href }] },
      { step_index: 3, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-13T15:46:16Z', tool_calls: [{ name: 'generate_image', args: { ImageName: 'scene_03' } }] },
      { step_index: 4, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: '2026-12-13T15:46:24Z', content: 'Generated', media: [{ mime_type: 'image/jpeg', uri: pathToFileURL(gen1File).href }] },
      { step_index: 5, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-13T15:46:34Z', tool_calls: [{ name: 'generate_image', args: { ImageName: 'scene_03_v2' } }] },
      { step_index: 6, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: '2026-12-13T15:46:42Z', content: 'Generated v2', media: [{ mime_type: 'image/png', uri: pathToFileURL(gen2File).href }] },
    ].map((row) => JSON.stringify(row)).join('\n') + '\n',
  )

  // Pro session with a native user-uploaded image (plain path, no file://) and a missing-file media entry
  const proLogs = join(proBrain, PRO_RAW, '.system_generated/logs')
  const proUploads = join(proBrain, PRO_RAW, '.user_uploaded')
  mkdirSync(proLogs, { recursive: true })
  mkdirSync(proUploads, { recursive: true })
  const uploadedFile = join(proUploads, 'uploaded_media_1.png')
  writeFileSync(uploadedFile, TINY_PNG)
  writeFileSync(
    join(proLogs, 'transcript_full.jsonl'),
    [
      { step_index: 0, source: 'USER_EXPLICIT', type: 'USER_INPUT', status: 'DONE', created_at: '2026-12-13T15:50:00Z', content: '<USER_REQUEST>\nLook at this\n</USER_REQUEST>', media: [{ mime_type: 'image/png', uri: uploadedFile }] },
      { step_index: 1, source: 'MODEL', type: 'PLANNER_RESPONSE', status: 'DONE', created_at: '2026-12-13T15:50:01Z', tool_calls: [{ name: 'generate_image', args: { ImageName: 'gone' } }] },
      { step_index: 2, source: 'MODEL', type: 'GENERIC', status: 'DONE', created_at: '2026-12-13T15:50:02Z', content: 'Deleted later', media: [{ mime_type: 'image/png', uri: pathToFileURL(join(proUploads, 'missing.png')).href }] },
    ].map((row) => JSON.stringify(row)).join('\n') + '\n',
  )

  const node = await startFakeNode(t)
  const runtime = createAgyRuntime({ agyBin: binary, agyDir: join(dir, 'pro-config'), home: dir, socketPath: node.path, log: () => {} })
  t.after(() => runtime.stop())
  runtime.start()
  await node.ready

  const ultraSid = `agy-ultra-${SUBAGENT_RAW}`
  const ultraPage = await node.peer.call('session.items', { session_id: ultraSid })
  const ultraImages = ultraPage.items.filter((it) => it.kind === 'image')
  assert.equal(ultraImages.length, 3)
  assert.ok(ultraImages.every((it) => Boolean(it.tool_use_id)), 'none of the 3 tool images may appear as right-side user bubbles')

  const [img0, img1, img2] = await Promise.all(
    ultraImages.map((it) => node.peer.call('session.image', { session_id: ultraSid, item_id: it.id })),
  )
  assert.deepEqual(img0, { mime: 'image/jpeg', data: TINY_JPG.toString('base64') })
  assert.deepEqual(img1, { mime: 'image/jpeg', data: TINY_JPG.toString('base64') })
  assert.deepEqual(img2, { mime: 'image/png', data: TINY_PNG.toString('base64') })

  const proSid = `agy-pro-${PRO_RAW}`
  const proPage = await node.peer.call('session.items', { session_id: proSid })
  const proUserImg = proPage.items.find((it) => it.kind === 'image' && !it.tool_use_id)
  const proMissingImg = proPage.items.find((it) => it.kind === 'image' && it.tool_use_id)
  assert.ok(proUserImg)
  assert.ok(proMissingImg)

  const servedUpload = await node.peer.call('session.image', { session_id: proSid, item_id: proUserImg.id })
  assert.deepEqual(servedUpload, { mime: 'image/png', data: TINY_PNG.toString('base64') })

  await assert.rejects(
    node.peer.call('session.image', { session_id: proSid, item_id: proMissingImg.id }),
    (err) => err.code === 'not_found',
  )
  await assert.rejects(
    node.peer.call('session.image', { session_id: proSid, item_id: '999#img0' }),
    (err) => err.code === 'not_found',
  )
})
