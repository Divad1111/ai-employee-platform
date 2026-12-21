// Node.js 22+. Verify the project's signed release manifest before starting Compose.
import { execFileSync } from 'node:child_process'
import { readFileSync, writeFileSync } from 'node:fs'
import { fileURLToPath, pathToFileURL } from 'node:url'
import { parseArgs } from 'node:util'

const directory = fileURLToPath(new URL('.', import.meta.url))
const manifest = 'images.json'
const bundle = 'images.sigstore.json'
const roles = {
  'control-plane': 'AIE_CONTROL_PLANE_IMAGE',
  migrate: 'AIE_CONTROL_PLANE_IMAGE',
  'admin-web': 'AIE_ADMIN_IMAGE',
  postgres: 'AIE_POSTGRES_IMAGE',
  'init-data': 'AIE_INIT_IMAGE',
  gateway: 'AIE_GATEWAY_IMAGE',
}
const platforms = ['linux/amd64', 'linux/arm64']
const digest = /^[a-z0-9][a-z0-9._:/-]*@sha256:[a-f0-9]{64}$/
const compose = ['compose', '-f', 'docker-compose.yml']

function run(program, args, options = {}) {
  return execFileSync(program, args, {
    cwd: directory, encoding: 'utf8', maxBuffer: 64 * 1024 * 1024,
    stdio: ['ignore', 'pipe', 'inherit'], ...options,
  })
}

function composeImages() {
  // Never print the full Compose config. It includes deployment secrets.
  const config = run('docker', [...compose, '--profile', 'public', 'config', '--format', 'json'])
  const { services } = JSON.parse(config)
  return Object.fromEntries(Object.entries(services).map(([name, service]) => [name, service.image]))
}

export function validateImages(images) {
  if (!images || Object.keys(images).length !== Object.keys(roles).length)
    throw new Error('Compose 服务与发布清单不一致')
  for (const name of Object.keys(roles)) {
    if (!digest.test(images[name])) throw new Error(name + ' 必须固定 SHA-256 镜像摘要')
  }
  if (images.migrate !== images['control-plane']) throw new Error('迁移和控制面必须使用同一镜像')
}

export function validateRelease(release, actual) {
  validateImages(release.images)
  validateImages(actual)
  for (const name of Object.keys(roles)) {
    const ref = release.images[name]
    if (actual[name] !== ref) throw new Error(name + ' 与签名清单不一致')
    for (const platform of platforms) {
      const sbom = release.sbom?.[ref]?.[platform]
      if (!/^SPDX-2\.\d+$/.test(sbom?.spdxVersion) ||
          !Array.isArray(sbom.packages) || !sbom.packages.length)
        throw new Error(name + ' 缺少有效的 ' + platform + ' SPDX 组件清单')
    }
  }
}

// CI scans immutable registry references, once per image and architecture.
function createRelease() {
  const images = composeImages()
  validateImages(images)
  const sbom = {}
  for (const ref of new Set(Object.values(images))) {
    sbom[ref] = {}
    for (const platform of platforms) {
      sbom[ref][platform] = JSON.parse(run('syft', [
        'scan', 'registry:' + ref, '--platform', platform, '-o', 'spdx-json',
      ]))
    }
  }
  validateRelease({ images, sbom }, images)
  writeFileSync(new URL(manifest, import.meta.url), JSON.stringify({ images, sbom }), { flag: 'wx' })
}

function main() {
  const { values: args } = parseArgs({ options: {
    create: { type: 'boolean' }, identity: { type: 'string' }, show: { type: 'boolean' },
    up: { type: 'boolean' }, public: { type: 'boolean' },
  } })
  if (args.create && Object.keys(args).length === 1) return createRelease()
  if (!args.identity || args.create || (args.show && args.up))
    throw new Error('用法 node verify-images.mjs --identity <受信任的发布工作流完整标识> [--show | --up [--public]]')

  const bytes = readFileSync(new URL(manifest, import.meta.url))
  run('cosign', ['verify-blob', '--bundle', bundle, '--certificate-identity', args.identity,
    '--certificate-oidc-issuer', 'https://token.actions.githubusercontent.com', manifest])
  if (!bytes.equals(readFileSync(new URL(manifest, import.meta.url)))) throw new Error('验签期间清单已变更')
  const release = JSON.parse(bytes)
  validateRelease(release, args.show ? release.images : composeImages())
  const env = {}
  for (const [name, variable] of Object.entries(roles)) env[variable] = release.images[name]
  if (args.show) {
    for (const [key, value] of Object.entries(env)) console.log(key + '=' + value)
    return
  }
  console.log('发布签名、镜像摘要与双架构 SPDX 清单校验通过')
  if (args.up) {
    const profile = args.public ? ['--profile', 'public'] : []
    run('docker', [...compose, ...profile, 'up', '-d', '--no-build', '--pull', 'always'],
      { stdio: 'inherit', env: { ...process.env, ...env } })
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(process.argv[1]).href) {
  try { main() } catch (error) {
    console.error(error.message)
    process.exitCode = 1
  }
}
