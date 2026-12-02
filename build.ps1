param(
  [string]$SigningKey = $env:SIGNING_KEY,
  [switch]$BuildOnly
)

$ErrorActionPreference = 'Stop'
if (-not $BuildOnly) {
  if (-not $SigningKey) { throw 'Provide the existing IQ Guard Ed25519 key with -SigningKey or SIGNING_KEY.' }
  $SigningKey = (Resolve-Path -LiteralPath $SigningKey).Path
}

function Invoke-BuildStep([string]$Command, [string[]]$Arguments) {
  & $Command @Arguments
  if ($LASTEXITCODE -ne 0) { throw "$Command exited with code $LASTEXITCODE" }
}

Push-Location $PSScriptRoot
try {
  Invoke-BuildStep go @('test', '-mod=readonly', './...')
  Invoke-BuildStep go @('vet', '-mod=readonly', './...')
  Push-Location login-worker
  try {
    Invoke-BuildStep npm.cmd @('ci', '--omit=dev', '--ignore-scripts', '--no-audit', '--no-fund')
  } finally { Pop-Location }

  Invoke-BuildStep tar @('-czf', 'assets/worker.tar.gz', '--exclude=node_modules/.cache', '--exclude=node_modules/.bin', '-C', 'login-worker', 'managed.cjs', 'lib', 'node_modules')
  $previousCgo = $env:CGO_ENABLED
  $previousOS = $env:GOOS
  $previousArch = $env:GOARCH
  try {
    $env:CGO_ENABLED = '0'
    foreach ($target in @(@('linux', 'amd64', 'iqguard'), @('linux', 'arm64', 'iqguard'), @('windows', 'amd64', 'iqguard.exe'))) {
      $env:GOOS = $target[0]
      $env:GOARCH = $target[1]
      $output = "runtimes/$($env:GOOS)-$($env:GOARCH)/$($target[2])"
      Invoke-BuildStep go @('build', '-mod=readonly', '-buildvcs=false', '-trimpath', '-ldflags=-s -w -buildid=', '-o', $output, './cmd/iqguard')
    }
  } finally {
    $env:CGO_ENABLED = $previousCgo
    $env:GOOS = $previousOS
    $env:GOARCH = $previousArch
  }
  if (-not $BuildOnly) {
    Invoke-BuildStep go @('run', '-mod=readonly', './tools/pack', '-key', $SigningKey)
    Invoke-BuildStep node @('tools/release/prepare.cjs')
  }
} finally { Pop-Location }
