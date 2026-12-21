import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'
import test from 'node:test'
import { validateRelease } from './verify-images.mjs'

function fixture() {
  const images = {}
  const sbom = {}
  for (const service of ['postgres', 'init-data', 'gateway', 'admin-web', 'control-plane']) {
    const ref = service + '@sha256:' + 'a'.repeat(64)
    images[service] = ref
    sbom[ref] = {}
    for (const platform of ['linux/amd64', 'linux/arm64']) {
      sbom[ref][platform] = { spdxVersion: 'SPDX-2.3', packages: [{ name: service }] }
    }
  }
  images.migrate = images['control-plane']
  return { images, sbom }
}

test('all Dockerfile bases and Compose dependency defaults are pinned', () => {
  for (const name of ['Dockerfile.admin', 'Dockerfile.server']) {
    const from = readFileSync(new URL(name, import.meta.url), 'utf8').match(/^FROM .+$/gm)
    assert.ok(from?.length)
    for (const line of from) assert.match(line, /@sha256:[a-f0-9]{64}(?: AS \w+)?$/i)
  }
  const compose = readFileSync(new URL('docker-compose.yml', import.meta.url), 'utf8')
  const refs = compose.match(/image: .*_IMAGE:-.+/g)
  assert.equal(refs.length, 3)
  for (const ref of refs) assert.match(ref, /@sha256:[a-f0-9]{64}\}$/)
})

test('accepts only the exact role mapping from the release', () => {
  const release = fixture()
  const { images } = release
  validateRelease(release, images)
  for (const change of [
    { gateway: 'caddy:2-alpine' }, { postgres: images.gateway },
    { migrate: images.postgres }, { extra: images.postgres }, { gateway: undefined },
  ]) {
    assert.throws(() => validateRelease(release, { ...images, ...change }))
  }
})

test('rejects missing or empty platform inventories', () => {
  const release = fixture()
  const ref = release.images.gateway
  release.sbom[ref]['linux/arm64'].packages = []
  assert.throws(() => validateRelease(release, release.images), /SPDX/)
  delete release.sbom[ref]
  assert.throws(() => validateRelease(release, release.images), /SPDX/)
})
