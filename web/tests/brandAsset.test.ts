import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'
import test from 'node:test'

async function asset(path: string) {
  return readFile(new URL(path, import.meta.url), 'utf8')
}

test('browser title and favicon use the sky-card identity', async () => {
  const [html, favicon] = await Promise.all([
    asset('../index.html'),
    asset('../public/favicon.svg')
  ])

  assert.match(html, /<title>sky-card平台<\/title>/)
  assert.doesNotMatch(html, /VoHive/)
  assert.match(favicon, /id="brand-gradient"/)
  assert.match(favicon, /#1fa574/)
  assert.match(favicon, /M22 9\.5 H14 A4\.25 4\.25 0 0 0 14 18/)
  assert.doesNotMatch(favicon, /6366f1|a855f7|字母 V/)
})
