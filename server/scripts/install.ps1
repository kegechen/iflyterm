<#
.SYNOPSIS
    iFlyTerm Windows 全自动一键安装与引导脚本（CF 优先加速下载最新版、自动配置服务与防火墙、交互式选择连接方式并输出扫码二维码）。
.DESCRIPTION
    小白只需在 PowerShell 执行一条命令，脚本自动完成：
    1. 自动检测并通过 Cloudflare 优先加速线路下载最新正式版 iFlyTerm（可信源 SHA-256 强校验，国内免翻墙），解压安装到 %LOCALAPPDATA%\iFlyTerm 并加入用户 PATH
    2. 自动备份并配置 Windows Terminal 透明镜像包壳与 AI CLI Hook（uninstall.ps1 可无痕还原）
    3. 交互式选择连接方式（官方公网加密中转 / Tailscale 组网 / 局域网直连），按所选方式自动配置后台服务与私网防火墙规则
    4. 直接在终端打印手机扫码二维码与配对引导
.EXAMPLE
    irm https://gh.ifly.qzz.io/iflyterm/main/server/scripts/get.ps1 | iex
    .\scripts\install.ps1
    .\scripts\install.ps1 -Pair
    .\scripts\install.ps1 -Mode relay -Invite ABCD-1234
    .\scripts\install.ps1 -Mode lan -Port 7681
    .\scripts\install.ps1 -Mode tailscale
    .\scripts\install.ps1 -DryRun
#>
[CmdletBinding()]
param(
    [string]$BinaryPath = '',
    [string]$InstallDir = (Join-Path $env:LOCALAPPDATA 'iFlyTerm'),
    [ValidateRange(1, 65535)]
    [int]$Port = 7681,
    [string]$Bind = '',
    [string]$DefaultCwd = '',
    [ValidateSet('', 'interactive', 'relay', 'tailscale', 'lan', 'none')]
    [string]$Mode = '',
    [string]$Invite = '',
    [string]$Version = '',
    [string]$Proxy = '',
    [switch]$UseHttps,
    [switch]$NoAuth,
    [switch]$AllowLan,
    [switch]$SkipTerminalConfig,
    [switch]$SkipHook,
    [switch]$SkipTailscale,
    [switch]$SkipFirewall,
    [switch]$ForceDownload,
    [switch]$NonInteractive,
    [switch]$Pair,
    [switch]$DryRun
)

$origErrorActionPreference = $ErrorActionPreference
$ErrorActionPreference = 'Stop'

# Validate string arguments against injection / control characters before any system calls.
if ($Bind -and ($Bind -ne 'auto') -and ($Bind -notmatch '^[0-9A-Za-z:][0-9A-Za-z._:-]*$')) {
    $ErrorActionPreference = $origErrorActionPreference
    throw "参数 -Bind 包含非法字符（当前值: $Bind）"
}
if ([string]::IsNullOrWhiteSpace($InstallDir) -or ($InstallDir -match '["''`\$\r\n\x00-\x1f]')) {
    $ErrorActionPreference = $origErrorActionPreference
    throw "参数 -InstallDir 包含不安全字符: $InstallDir"
}
if ($DefaultCwd -and ($DefaultCwd -match '["''`\$\r\n\x00-\x1f]')) {
    $ErrorActionPreference = $origErrorActionPreference
    throw "参数 -DefaultCwd 包含不安全字符: $DefaultCwd"
}

try { [Console]::OutputEncoding = [System.Text.Encoding]::UTF8 } catch {}
try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {}

$taskName = 'iFlyTerm-Web'
$scriptDir = if ($PSScriptRoot) { $PSScriptRoot } else { '' }
$repoRoot = if ($scriptDir) { Split-Path -Parent $scriptDir } else { '' }
$manifestPath = Join-Path $InstallDir 'install-manifest.json'

# Keep host and repo split so proxy raw-file rewriters never double-wrap download URLs.
# Trust model: bootstrap fetches SHA256SUMS.txt only from built-in trusted HTTPS sources
# (Cloudflare mirror gh.ifly.qzz.io first, then direct github.com); subsequent `iflyterm upgrade`
# additionally enforces Ed25519 signature verification (SHA256SUMS.txt.sig).
$ghHost = 'github.com'
$repoSlug = 'kegechen/iflyterm'
$defaultPrimaryProxy = 'https://gh.ifly.qzz.io/'
$publicProxies = @('https://gh-proxy.com/', 'https://ghfast.top/')
$apkPortalUrl = 'https://gh.ifly.qzz.io/iflyterm/download/latest'

function Write-Step([string]$msg) { Write-Host "`n==> $msg" -ForegroundColor Cyan }
function Write-Ok([string]$msg)   { Write-Host "  [OK] $msg" -ForegroundColor Green }
function Write-Warn([string]$msg) { Write-Host "  [WARN] $msg" -ForegroundColor Yellow }
function Write-Info([string]$msg) { Write-Host "  $msg" -ForegroundColor Gray }

function Get-IwrExtraParams {
    if ($PSVersionTable.PSVersion.Major -lt 6) {
        return @{ UseBasicParsing = $true }
    }
    return @{}
}

function Assert-ResponseHttps($resp, [string]$requestUrl) {
    if (-not $resp -or -not $resp.BaseResponse) { return }
    $finalUri = $null
    if ($resp.BaseResponse.PSObject.Properties['ResponseUri'] -and $resp.BaseResponse.ResponseUri) {
        $finalUri = $resp.BaseResponse.ResponseUri
    } elseif ($resp.BaseResponse.PSObject.Properties['RequestMessage'] -and $resp.BaseResponse.RequestMessage -and $resp.BaseResponse.RequestMessage.RequestUri) {
        $finalUri = $resp.BaseResponse.RequestMessage.RequestUri
    }
    if ($finalUri -and ($finalUri.Scheme -ine 'https')) {
        throw "拒绝 HTTPS->HTTP 降级跳转: $requestUrl -> $finalUri"
    }
}

function Normalize-ProxyPrefix([string]$raw) {
    if ([string]::IsNullOrWhiteSpace($raw)) { return '' }
    $s = $raw.Trim()
    if ($s -match '^(?i)(direct|none|off)$') { return '' }
    if ($s -match '[\s@#\?\x00-\x1f]') {
        throw "无效的加速前缀（禁止空白、@、?、# 或控制字符）: $raw"
    }
    if ($s -notmatch '^(?i)https://') {
        if ($s -match '://') { throw "仅支持 https:// 加速前缀: $raw" }
        $s = "https://$s"
    }
    try {
        $u = [Uri]$s
    } catch {
        throw "无效的加速前缀 URL: $raw"
    }
    if ($u.Scheme -ine 'https' -or [string]::IsNullOrWhiteSpace($u.Host) -or $u.UserInfo -or $u.Query -or $u.Fragment) {
        throw "无效的加速前缀（需含合法主机名且不含凭据或查询参数）: $raw"
    }
    $norm = $u.AbsoluteUri
    if (-not $norm.EndsWith('/')) { $norm += '/' }
    return $norm
}

function Build-TierUrl([string]$prefix, [string]$rawUrl) {
    if ([string]::IsNullOrWhiteSpace($prefix)) { return $rawUrl }
    if ($rawUrl.StartsWith($prefix, [System.StringComparison]::OrdinalIgnoreCase)) { return $rawUrl }
    return "$prefix$rawUrl"
}

function Get-DownloadTiers([bool]$trustedOnly) {
    $tiers = New-Object System.Collections.ArrayList
    $seen = @{}
    $addTier = {
        param([string]$pfx, [string]$lbl)
        $key = $pfx.ToLowerInvariant()
        if (-not $seen.ContainsKey($key)) {
            $seen[$key] = $true
            [void]$tiers.Add(@{ Prefix = $pfx; Label = $lbl })
        }
    }

    # Always prioritize built-in Cloudflare acceleration (gh.ifly.qzz.io) first so mainland China
    # users who cannot reach GitHub directly can download smoothly.
    $cfNorm = Normalize-ProxyPrefix $defaultPrimaryProxy
    if ($trustedOnly) {
        # Metadata (SHA256SUMS.txt) only trusts built-in Cloudflare mirror + direct GitHub,
        # never arbitrary third-party proxies.
        & $addTier $cfNorm 'Cloudflare 加速 (gh.ifly.qzz.io)'
        & $addTier '' 'GitHub 直连'
        return $tiers.ToArray()
    }

    $userProxyRaw = if ($Proxy) { $Proxy } elseif ($env:IFLYTERM_GH_PROXY) { $env:IFLYTERM_GH_PROXY } else { '' }
    if ($userProxyRaw) {
        $userNorm = Normalize-ProxyPrefix $userProxyRaw
        if ($userNorm) {
            & $addTier $userNorm ($userNorm -replace '^https://|/$', '')
        }
    }
    & $addTier $cfNorm 'Cloudflare 加速 (gh.ifly.qzz.io)'
    foreach ($pub in $publicProxies) {
        $norm = Normalize-ProxyPrefix $pub
        if ($norm) {
            & $addTier $norm ($norm -replace '^https://|/$', '')
        }
    }
    & $addTier '' 'GitHub 直连'
    return $tiers.ToArray()
}

function Invoke-TextDownloadWithTiers([string]$rawUrl, [bool]$trustedOnly, [int]$timeoutSec = 20) {
    $extra = Get-IwrExtraParams
    $lastErr = $null
    $tiers = @(Get-DownloadTiers -trustedOnly $trustedOnly)
    foreach ($tier in $tiers) {
        $url = Build-TierUrl $tier.Prefix $rawUrl
        try {
            $resp = Invoke-WebRequest -Uri $url -TimeoutSec $timeoutSec -ErrorAction Stop @extra
            Assert-ResponseHttps $resp $url
            if ($resp -and $null -ne $resp.Content) {
                $text = if ($resp.Content -is [byte[]]) {
                    [System.Text.Encoding]::UTF8.GetString($resp.Content)
                } else {
                    [string]$resp.Content
                }
                if ($text.Length -gt 0 -and $text[0] -eq [char]0xFEFF) {
                    $text = $text.Substring(1)
                }
                if (-not [string]::IsNullOrWhiteSpace($text)) {
                    return @{ Content = $text; Via = $tier.Label }
                }
            }
        } catch {
            $lastErr = $_.Exception.Message
        }
    }
    throw "下载失败 ($rawUrl): $lastErr"
}

function Invoke-VerifiedArchiveDownload([string]$rawUrl, [string]$outFile, [string]$expectedHash, [int]$timeoutSec = 180) {
    $extra = Get-IwrExtraParams
    $lastErr = $null
    $tiers = @(Get-DownloadTiers -trustedOnly $false)
    $tierIdx = 0
    foreach ($tier in $tiers) {
        $url = Build-TierUrl $tier.Prefix $rawUrl
        try {
            if (Test-Path $outFile) { Remove-Item $outFile -Force -ErrorAction SilentlyContinue }
            $resp = Invoke-WebRequest -Uri $url -OutFile $outFile -PassThru -TimeoutSec $timeoutSec -ErrorAction Stop @extra
            Assert-ResponseHttps $resp $url
            if ((Test-Path $outFile) -and ((Get-Item $outFile).Length -gt 0)) {
                $actualHash = (Get-FileHash -Path $outFile -Algorithm SHA256).Hash.ToLowerInvariant()
                if ($actualHash -eq $expectedHash) {
                    return $tier.Label
                }
                Remove-Item $outFile -Force -ErrorAction SilentlyContinue
                $lastErr = "SHA-256 不匹配（可能为镜像限流页或文件损坏）"
                if ($tierIdx -lt ($tiers.Count - 1)) {
                    Write-Warn "安装包校验未通过，自动切换备用线路重试..."
                }
            }
        } catch {
            if (Test-Path $outFile) { Remove-Item $outFile -Force -ErrorAction SilentlyContinue }
            $lastErr = $_.Exception.Message
            if ($tierIdx -lt ($tiers.Count - 1)) {
                Write-Warn "当前线路下载失败，自动切换备用线路重试..."
            }
        }
        $tierIdx++
    }
    throw "所有下载线路均失败或未通过 SHA-256 校验 ($rawUrl): $lastErr"
}

function Get-InstalledVersionTag([string]$exePath) {
    if (-not (Test-Path $exePath)) { return '' }
    $prevEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $out = (& $exePath --version 2>$null) -join ' '
        if ($LASTEXITCODE -eq 0 -and ($out -match '(v[0-9]+\.[0-9]+\.[0-9]+)')) {
            return $Matches[1]
        }
    } catch {} finally {
        $ErrorActionPreference = $prevEAP
    }
    return ''
}

function Download-LatestWindowsBundle([string]$targetVersion) {
    if ($targetVersion -and ($targetVersion -notmatch '^v?[0-9]+\.[0-9]+\.[0-9]+$')) {
        throw "无效的版本号: $targetVersion"
    }
    $relBase = if ($targetVersion) {
        $normTag = if ($targetVersion.StartsWith('v')) { $targetVersion } else { "v$targetVersion" }
        "https://$ghHost/$repoSlug/releases/download/$normTag"
    } else {
        "https://$ghHost/$repoSlug/releases/latest/download"
    }

    Write-Info "正在检查最新版本..."
    $sumsRes = Invoke-TextDownloadWithTiers -rawUrl "$relBase/SHA256SUMS.txt" -trustedOnly $true -timeoutSec 20
    $sumsText = $sumsRes.Content

    $assetName = ''
    $expectedHash = ''
    $releaseTag = ''
    $apkName = ''
    foreach ($line in ($sumsText -split "`r?`n")) {
        $t = $line.Trim()
        if ($t -match '^([0-9a-fA-F]{64})\s+\*?(\S+)$') {
            $h = $Matches[1].ToLowerInvariant()
            $f = $Matches[2]
            if ($f -match '^iFlyTerm-server-(v[0-9]+\.[0-9]+\.[0-9]+)-windows-amd64\.zip$') {
                $assetName = $f
                $expectedHash = $h
                $releaseTag = $Matches[1]
            } elseif ($f -match '^iFlyTerm-v[0-9]+\.[0-9]+\.[0-9]+-arm64-release\.apk$') {
                $apkName = $f
            }
        }
    }
    if (-not $assetName -or -not $expectedHash) {
        throw "未在 SHA256SUMS.txt 中找到 Windows 安装包条目，请稍后重试或访问 $apkPortalUrl 手动下载。"
    }

    $installedExe = Join-Path $InstallDir 'iflyterm.exe'
    $curTag = Get-InstalledVersionTag $installedExe
    if ((-not $ForceDownload) -and $curTag -and ($curTag -eq $releaseTag)) {
        Write-Ok "本机已安装最新版本 $releaseTag，跳过重复下载。"
        return @{
            ExePath    = $installedExe
            ExtractDir = ''
            VersionTag = $releaseTag
            ApkName    = $apkName
            TempRoot   = ''
        }
    }

    $tempRoot = Join-Path ([System.IO.Path]::GetTempPath()) ("iflyterm-setup-" + [Guid]::NewGuid().ToString('N').Substring(0, 8))
    New-Item -ItemType Directory -Path $tempRoot -Force | Out-Null
    try {
        $zipPath = Join-Path $tempRoot $assetName
        $extractDir = Join-Path $tempRoot 'bundle'

        $dlUrl = "https://$ghHost/$repoSlug/releases/download/$releaseTag/$assetName"
        Write-Info "发现最新版本 $releaseTag，正在下载 $assetName ..."
        $null = Invoke-VerifiedArchiveDownload -rawUrl $dlUrl -outFile $zipPath -expectedHash $expectedHash -timeoutSec 180
        Write-Ok "已下载并校验通过 $assetName"

        Expand-Archive -Path $zipPath -DestinationPath $extractDir -Force
        $exePath = Join-Path $extractDir 'iflyterm.exe'
        if (-not (Test-Path $exePath)) {
            throw "解压后的安装包中未找到 iflyterm.exe。"
        }
        return @{
            ExePath    = $exePath
            ExtractDir = $extractDir
            VersionTag = $releaseTag
            ApkName    = $apkName
            TempRoot   = $tempRoot
        }
    } catch {
        Remove-Item $tempRoot -Recurse -Force -ErrorAction SilentlyContinue
        throw
    }
}

function Stop-ExistingWebDaemons([string]$exePath) {
    # Prefer graceful stop via CLI first (handles paths with spaces and notifies relay cleanly).
    if ($exePath -and (Test-Path $exePath)) {
        $prevEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            & $exePath web-daemon stop 2>$null | Out-Null
        } catch {} finally {
            $ErrorActionPreference = $prevEAP
        }
    }
    # Fallback: stop any remaining web daemon processes (NEVER kill active `run` terminal tabs!).
    $webCmdRe = '(?i)(?:^|[\s"\\])(?:iflyterm|tailterm|wt-mirror)(?:\.exe)?"?\s+web(?:\s|$)'
    $webProcs = Get-CimInstance Win32_Process -Filter "Name='iflyterm.exe' OR Name='tailterm.exe' OR Name='wt-mirror.exe'" -ErrorAction SilentlyContinue |
        Where-Object { $_.CommandLine -match $webCmdRe }
    foreach ($p in $webProcs) {
        Stop-Process -Id $p.ProcessId -Force -ErrorAction SilentlyContinue
    }
    Start-Sleep -Milliseconds 350
}

function Test-IsAdmin {
    try {
        $id = [Security.Principal.WindowsIdentity]::GetCurrent()
        $p = New-Object Security.Principal.WindowsPrincipal($id)
        return $p.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
    } catch {
        return $false
    }
}

function Test-IFlyTermFirewallRuleValid([string]$ruleName, [int]$targetPort) {
    $rules = @(Get-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue | Where-Object {
        $_.Enabled -eq 'True' -and $_.Action -eq 'Allow' -and $_.Direction -eq 'Inbound'
    })
    if ($rules.Count -eq 0) { return $false }
    foreach ($r in $rules) {
        $pf = Get-NetFirewallPortFilter -AssociatedNetFirewallRule $r -ErrorAction SilentlyContinue
        $af = Get-NetFirewallAddressFilter -AssociatedNetFirewallRule $r -ErrorAction SilentlyContinue
        $portOk = $pf -and ($pf.Protocol -ieq 'TCP') -and (@($pf.LocalPort) -contains "$targetPort")
        $remoteList = if ($af) { @($af.RemoteAddress) } else { @() }
        $isWideOpen = ($remoteList.Count -eq 0) -or ($remoteList | Where-Object { $_ -ieq 'Any' -or $_ -eq '*' -or $_ -eq '0.0.0.0/0' -or $_ -eq '::/0' })
        if ($portOk -and (-not $isWideOpen)) {
            return $true
        }
    }
    return $false
}

function Ensure-IFlyTermFirewallRule([int]$targetPort) {
    if ($SkipFirewall) {
        Write-Warn "已指定 -SkipFirewall，跳过防火墙规则配置。"
        return $true
    }
    $ruleName = "iFlyTerm-Web (Port $targetPort)"
    if (Test-IFlyTermFirewallRuleValid -ruleName $ruleName -targetPort $targetPort) {
        Write-Ok "Windows 防火墙已放行端口 $targetPort（$ruleName，仅限私网/Tailscale）"
        return $true
    }
    if ($DryRun) {
        Write-Ok "[DryRun] 将添加 Windows 防火墙入站规则：$ruleName（仅放行局域网私有网段与 Tailscale 网段）"
        return $true
    }

    $remoteSubnets = @('LocalSubnet', '10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16', '100.64.0.0/10')
    if (Test-IsAdmin) {
        try {
            Remove-NetFirewallRule -DisplayName $ruleName -ErrorAction SilentlyContinue
            New-NetFirewallRule -DisplayName $ruleName -Direction Inbound -Action Allow -Protocol TCP `
                -LocalPort $targetPort -RemoteAddress $remoteSubnets -Profile Any `
                -Description 'Allow iFlyTerm mobile access from private LAN and Tailscale only' | Out-Null
            Write-Ok "已自动放行 Windows 防火墙端口 $targetPort（仅限局域网与 Tailscale 访问）"
            return $true
        } catch {
            Write-Warn "自动添加防火墙规则失败：$($_.Exception.Message)"
            return $false
        }
    }

    Write-Info "即将弹出系统管理员确认框（UAC），用于自动放行防火墙端口 $targetPort（仅限局域网/Tailscale 内网访问），请点击「是」..."
    $safePort = [int]$targetPort
    $elevatedScript = @"
`$ErrorActionPreference = 'Stop'
`$rn = 'iFlyTerm-Web (Port $safePort)'
Remove-NetFirewallRule -DisplayName `$rn -ErrorAction SilentlyContinue
New-NetFirewallRule -DisplayName `$rn -Direction Inbound -Action Allow -Protocol TCP -LocalPort $safePort -RemoteAddress LocalSubnet,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,100.64.0.0/10 -Profile Any -Description 'Allow iFlyTerm mobile access from private LAN and Tailscale only' | Out-Null
"@
    $encoded = [Convert]::ToBase64String([System.Text.Encoding]::Unicode.GetBytes($elevatedScript))
    try {
        $psExe = if (Get-Command powershell.exe -ErrorAction SilentlyContinue) { 'powershell.exe' } else { 'pwsh.exe' }
        $proc = Start-Process -FilePath $psExe -ArgumentList @('-NoProfile', '-ExecutionPolicy', 'Bypass', '-EncodedCommand', $encoded) -Verb RunAs -WindowStyle Hidden -Wait -PassThru -ErrorAction Stop
        if ($proc -and $proc.ExitCode -eq 0 -and (Test-IFlyTermFirewallRuleValid -ruleName $ruleName -targetPort $safePort)) {
            Write-Ok "已自动放行 Windows 防火墙端口 $safePort（仅限局域网与 Tailscale 访问）"
            return $true
        }
    } catch {
        Write-Warn "未能自动获取管理员权限（可能点了「否」），手机可能暂时连不上本机端口 $safePort。"
    }
    Write-Info "如需手动放行，请以管理员身份打开 PowerShell 执行："
    Write-Host "  New-NetFirewallRule -DisplayName '$ruleName' -Direction Inbound -Action Allow -Protocol TCP -LocalPort $safePort -RemoteAddress LocalSubnet,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,100.64.0.0/10 -Profile Any" -ForegroundColor Yellow
    return $false
}

function Register-AndStartService([string]$exePath, [string]$webArgs, [string]$listenDesc) {
    # Normalize `web-daemon start ...` to foreground `web ...` so Task Scheduler supervises the
    # real long-lived daemon process directly and RestartCount=3 actually restarts on crash.
    $supervisedArgs = ($webArgs -replace '^\s*web-daemon\s+start\b', 'web').Trim()
    if (-not $supervisedArgs) {
        $supervisedArgs = "web --bind 127.0.0.1 --port $Port"
    }
    $conhostExe = Join-Path $env:SystemRoot 'System32\conhost.exe'
    $useHeadlessConhost = ([System.Environment]::OSVersion.Version.Build -ge 18362) -and (Test-Path -LiteralPath $conhostExe)
    if ($DryRun) {
        if ($useHeadlessConhost) {
            Write-Ok "[DryRun] 将注册常驻托管计划任务 $taskName -> `"$conhostExe`" --headless -- `"$exePath`" $supervisedArgs"
        } else {
            Write-Ok "[DryRun] 将注册常驻托管计划任务 $taskName -> `"$exePath`" $supervisedArgs"
        }
        return $true
    }
    Stop-ExistingWebDaemons $exePath

    foreach ($oldTask in @('TailTerm-Web', 'wt-mirror-web')) {
        if (Get-ScheduledTask -TaskName $oldTask -ErrorAction SilentlyContinue) {
            Stop-ScheduledTask -TaskName $oldTask -ErrorAction SilentlyContinue
            Unregister-ScheduledTask -TaskName $oldTask -Confirm:$false -ErrorAction SilentlyContinue
            Write-Ok "已清理旧版计划任务 $oldTask"
        }
    }

    $taskUserId = [System.Security.Principal.WindowsIdentity]::GetCurrent().Name
    # Run foreground `web ...` directly via `conhost.exe --headless` (Win10 1903 build 18362+ / Win11 inbox)
    # so Task Scheduler supervises the real daemon with zero console flash and honors RestartCount=3.
    if ($useHeadlessConhost) {
        $action = New-ScheduledTaskAction -Execute $conhostExe -Argument "--headless -- `"$exePath`" $supervisedArgs"
    } else {
        $action = New-ScheduledTaskAction -Execute $exePath -Argument $supervisedArgs
    }
    $trigger = New-ScheduledTaskTrigger -AtLogOn -User $taskUserId
    $settings = New-ScheduledTaskSettingsSet `
        -AllowStartIfOnBatteries `
        -DontStopIfGoingOnBatteries `
        -ExecutionTimeLimit ([TimeSpan]::Zero) `
        -RestartCount 3 `
        -RestartInterval (New-TimeSpan -Minutes 1) `
        -MultipleInstances IgnoreNew
    $principal = New-ScheduledTaskPrincipal -UserId $taskUserId -LogonType Interactive -RunLevel Limited
    Register-ScheduledTask -TaskName $taskName -Action $action -Trigger $trigger -Settings $settings -Principal $principal -Force | Out-Null
    Start-ScheduledTask -TaskName $taskName

    $ready = $false
    $prevEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        for ($i = 0; $i -lt 24; $i++) {
            Start-Sleep -Milliseconds 250
            $stOut = (& $exePath relay status --json 2>$null) -join "`n"
            if ($LASTEXITCODE -eq 0 -and $stOut -and ($stOut -notmatch 'web daemon not running')) {
                $ready = $true
                break
            }
        }
    } finally {
        $ErrorActionPreference = $prevEAP
    }
    if ($ready) {
        Write-Ok "后台服务 $taskName 已无窗口静默启动并就绪（$listenDesc）"
    } else {
        Write-Warn "后台服务 $taskName 已启动，等待管理面就绪超时（6s），如配对失败可稍后重试"
    }
    return $ready
}

function Find-TailscaleExe {
    $cmd = Get-Command tailscale -ErrorAction SilentlyContinue
    if ($cmd -and $cmd.Source) { return $cmd.Source }
    $cands = @(
        (Join-Path $env:ProgramFiles 'Tailscale\tailscale.exe'),
        (Join-Path ${env:ProgramFiles(x86)} 'Tailscale\tailscale.exe')
    )
    foreach ($c in $cands) {
        if ($c -and (Test-Path $c)) { return $c }
    }
    return ''
}

function Get-TailscaleStatusInfo {
    $tsExe = Find-TailscaleExe
    if (-not $tsExe) {
        return @{ Installed = $false; Running = $false; State = '未安装'; IP = '' }
    }
    $prevEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $raw = (& $tsExe status --json 2>$null) -join "`n"
        if ($LASTEXITCODE -eq 0 -and $raw) {
            $st = $raw | ConvertFrom-Json
            $ip4 = ''
            if ($st.Self -and $st.Self.TailscaleIPs) {
                $ip4 = @($st.Self.TailscaleIPs | Where-Object { $_ -match '^\d+\.\d+\.\d+\.\d+$' }) | Select-Object -First 1
            }
            $running = ($st.BackendState -eq 'Running') -and (-not [string]::IsNullOrWhiteSpace($ip4))
            return @{ Installed = $true; Running = $running; State = [string]$st.BackendState; IP = [string]$ip4 }
        }
    } catch {} finally {
        $ErrorActionPreference = $prevEAP
    }
    return @{ Installed = $true; Running = $false; State = '未启动或未登录'; IP = '' }
}

function Get-LocalLanCandidates([string]$exePath, [int]$targetPort) {
    $cands = New-Object System.Collections.ArrayList
    # Prefer binary's own --direct --json detection when available (v0.7.1+)
    $prevEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $raw = (& $exePath pair --direct --port $targetPort --json 2>$null) -join "`n"
        if ($LASTEXITCODE -eq 0 -and $raw) {
            $obj = $raw | ConvertFrom-Json
            if ($obj.PSObject.Properties['candidates'] -and $obj.candidates) {
                foreach ($c in $obj.candidates) {
                    if ($c.ip) {
                        [void]$cands.Add(@{ IP = [string]$c.ip; Interface = [string]$c.interface })
                    }
                }
                if ($cands.Count -gt 0) { return $cands.ToArray() }
            }
        }
    } catch {} finally {
        $ErrorActionPreference = $prevEAP
    }

    # Pure-PowerShell fallback for older binaries or edge environments
    $skipRe = '(?i)(tailscale|vethernet|wsl|docker|vmware|vmnet|virtualbox|vbox|hyper-v|zerotier|wireguard|loopback|bluetooth|npcap|clash|mihomo|sing-box|singbox|flclash|v2ray|warp|cloudflare|tun|tap)'
    try {
        $ips = Get-NetIPAddress -AddressFamily IPv4 -ErrorAction SilentlyContinue | Where-Object {
            $_.IPAddress -match '^(192\.168\.|10\.|172\.(1[6-9]|2[0-9]|3[01])\.)' -and
            $_.InterfaceAlias -notmatch $skipRe -and
            $_.PrefixOrigin -ne 'WellKnown'
        } | Sort-Object @{ Expression = {
            if ($_.IPAddress -eq '192.168.137.1' -or $_.InterfaceAlias -like '本地连接*' -or $_.InterfaceAlias -like 'Local Area Connection*') { 9 }
            elseif ($_.IPAddress -like '192.168.*') { 0 }
            elseif ($_.IPAddress -like '10.*') { 1 }
            else { 2 }
        } }, IPAddress
        $seen = @{}
        foreach ($item in $ips) {
            if (-not $seen.ContainsKey($item.IPAddress)) {
                $seen[$item.IPAddress] = $true
                [void]$cands.Add(@{ IP = [string]$item.IPAddress; Interface = [string]$item.InterfaceAlias })
            }
        }
    } catch {}
    return $cands.ToArray()
}

function Test-PrivateIPv4([string]$ipStr) {
    if ([string]::IsNullOrWhiteSpace($ipStr)) { return $false }
    $s = $ipStr.Trim()
    $ipObj = $null
    if (-not [System.Net.IPAddress]::TryParse($s, [ref]$ipObj)) { return $false }
    if ($ipObj.AddressFamily -ne [System.Net.Sockets.AddressFamily]::InterNetwork) { return $false }
    $b = $ipObj.GetAddressBytes()
    return ($b[0] -eq 10) -or ($b[0] -eq 192 -and $b[1] -eq 168) -or ($b[0] -eq 172 -and $b[1] -ge 16 -and $b[1] -le 31)
}

function Test-RelayAlreadyLoggedIn([string]$exePath) {
    $prevEAP = $ErrorActionPreference
    $ErrorActionPreference = 'Continue'
    try {
        $raw = (& $exePath relay status --json 2>$null) -join "`n"
        if ($LASTEXITCODE -eq 0 -and $raw) {
            $st = $raw | ConvertFrom-Json
            $isEnabled = $st.PSObject.Properties['enabled'] -and [bool]$st.enabled
            $hasUrl = $st.PSObject.Properties['relay_url'] -and (-not [string]::IsNullOrWhiteSpace([string]$st.relay_url))
            $isConn = $st.PSObject.Properties['connected'] -and [bool]$st.connected
            $hasSub = $st.PSObject.Properties['passport_sub'] -and (-not [string]::IsNullOrWhiteSpace([string]$st.passport_sub))
            if ($isEnabled -and $hasUrl -and ($isConn -or $hasSub)) {
                return $true
            }
        }
    } catch {} finally {
        $ErrorActionPreference = $prevEAP
    }
    return $false
}

function Invoke-RelaySetupFlow([string]$exePath, [string]$inviteCode, [bool]$interactive) {
    Write-Step "配置方式：官方公网加密中转（无需改防火墙）"
    $webArgs = "web --bind 127.0.0.1 --port $Port"
    if ($NoAuth) { $webArgs += ' --no-auth' }
    [void](Register-AndStartService -exePath $exePath -webArgs $webArgs -listenDesc "仅本机 127.0.0.1:$Port + E2EE 中转")
    if ($DryRun) { return 'done' }

    if ($inviteCode) {
        Write-Step "使用邀请码激活并生成手机配对二维码"
        $inviteCode | & $exePath pair --relay --invite-stdin --wait | Out-Host
        return 'done'
    }

    if (-not $interactive) {
        Write-Step "启动官方公网加密中转配对向导"
        & $exePath pair --relay --wait | Out-Host
        return 'done'
    }

    if (Test-RelayAlreadyLoggedIn $exePath) {
        Write-Ok "检测到本机已有中转通行证，直接生成手机扫码配对二维码..."
        & $exePath pair --relay --wait | Out-Host
        return 'done'
    }

    while ($true) {
        Write-Host ""
        Write-Host "请选择领取官方中转通行证的方式：" -ForegroundColor Cyan
        Write-Host "  [1] 我有邀请码（输入邀请码直接激活）" -ForegroundColor White
        Write-Host "  [2] 没有邀请码，自助领取（脚本打印授权链接，点击按提示操作即可）" -ForegroundColor White
        Write-Host "  [b] 返回重新选择连接方式" -ForegroundColor Gray
        $sub = (Read-Host "请输入 [1/2/b]（直接回车默认 2）").Trim().ToLowerInvariant()
        if ($sub -eq 'b') { return 'back' }
        if ($sub -eq '') { $sub = '2' }

        if ($sub -eq '1') {
            $code = (Read-Host "请输入邀请码（输入 b 返回）").Trim()
            if ($code -eq 'b' -or $code -eq 'B') { continue }
            if (-not $code) {
                Write-Warn "邀请码不能为空，请重新输入。"
                continue
            }
            Write-Info "正在验证邀请码并生成手机配对二维码..."
            $prevEAP = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            try {
                $code | & $exePath pair --relay --invite-stdin --wait | Out-Host
                $rc = $LASTEXITCODE
            } finally {
                $ErrorActionPreference = $prevEAP
            }
            if ($rc -eq 0) { return 'done' }
            Write-Warn "邀请码验证或配对未完成，你可以重试其他邀请码或改用自助领取。"
        } elseif ($sub -eq '2') {
            Write-Host ""
            Write-Info "接下来终端会显示一个授权链接和二维码："
            Write-Info "  · 请在电脑或手机浏览器打开该链接，按网页提示完成自助领取；"
            Write-Info "  · 领取完成后这里会自动继续，并立刻弹出手机配对二维码！"
            Write-Host ""
            $prevEAP = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            try {
                & $exePath pair --relay --wait | Out-Host
                $rc = $LASTEXITCODE
            } finally {
                $ErrorActionPreference = $prevEAP
            }
            if ($rc -eq 0) { return 'done' }
            Write-Warn "自助领取或配对未完成，可重新选择或按 Ctrl+C 退出。"
        } else {
            Write-Warn "请输入 1、2 或 b。"
        }
    }
}

function Invoke-TailscaleSetupFlow([string]$exePath, [bool]$interactive) {
    Write-Step "配置方式：Tailscale 组网（不走中转，出门也能直连）"
    while ($true) {
        $ts = Get-TailscaleStatusInfo
        if ($ts.Running) {
            Write-Ok "已检测到 Tailscale 在线（IP：$($ts.IP)）"
            break
        }
        if (-not $ts.Installed) {
            Write-Warn "当前电脑尚未安装 Tailscale。"
            Write-Host ""
            Write-Host "请按下面 3 步先在电脑上装好 Tailscale（免费，手机端不用装）：" -ForegroundColor Cyan
            Write-Host "  1. 打开官网下载 Windows 客户端：https://tailscale.com/download" -ForegroundColor Yellow
            Write-Host "  2. 双击安装完成后，点击任务栏右下角的 Tailscale 图标登录账号" -ForegroundColor White
            Write-Host "  3. 确认状态显示「Connected / 已连接」即可" -ForegroundColor White
        } else {
            Write-Warn "已检测到 Tailscale，但当前未登录或未连接（状态：$($ts.State)）。"
            Write-Host "  请点击任务栏右下角的 Tailscale 图标并登录你的账号，使其显示已连接。" -ForegroundColor White
        }
        if (-not $interactive) {
            Write-Warn "非交互模式下跳过等待。装好并登录 Tailscale 后，重新运行本脚本选择 Tailscale 即可。"
            return 'done'
        }
        $ans = (Read-Host "`n装好并登录后按回车重新检测（输入 b 返回重选连接方式）").Trim().ToLowerInvariant()
        if ($ans -eq 'b') { return 'back' }
    }

    # Omit --bind so iflyterm web binds both 127.0.0.1:<Port> and <TailscaleIP>:<Port>.
    # Default to Token authentication; only disable auth if -NoAuth is explicitly passed.
    $webArgs = "web --port $Port"
    if ($NoAuth) { $webArgs += ' --no-auth' }
    [void](Register-AndStartService -exePath $exePath -webArgs $webArgs -listenDesc "本机 + Tailscale ($($ts.IP):$Port)")
    [void](Ensure-IFlyTermFirewallRule -targetPort $Port)
    if (-not $DryRun) {
        Write-Step "生成 Tailscale 手机扫码配对二维码"
        $pairArgs = @('pair', '--port', "$Port")
        if ($UseHttps) { $pairArgs += '--https' }
        $prevEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        $pairRc = 0
        try {
            & $exePath @pairArgs | Out-Host
            $pairRc = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $prevEAP
        }
        if ($pairRc -ne 0) {
            Write-Warn "生成 Tailscale 配对二维码返回异常 (exit=$pairRc)，请检查上方提示。"
        } elseif ($interactive) {
            [void](Read-Host "扫码配对完成后按回车继续查看后续指引")
        }
    }
    return 'done'
}

function Invoke-LanSetupFlow([string]$exePath, [bool]$interactive) {
    Write-Step "配置方式：局域网直连（同 Wi-Fi，免账号免中转）"
    if ($NoAuth) {
        Write-Warn "安全提示：已指定 -NoAuth（免密私网访问），仅建议在家庭或可信私有 Wi-Fi 使用，请勿在公共/公司/校园开放 Wi-Fi 开启。"
    } else {
        Write-Warn "安全提示：局域网直连默认启用 Token 鉴权并仅放行私网，仍建议仅在家庭或可信私有 Wi-Fi 使用，请勿在公共/公司/校园开放 Wi-Fi 开启。"
    }
    $cands = @(Get-LocalLanCandidates -exePath $exePath -targetPort $Port)
    $selectedIp = ''
    if ($cands.Count -eq 1) {
        $selectedIp = $cands[0].IP
        Write-Ok "已自动识别局域网 IP：$selectedIp ($($cands[0].Interface))"
    } elseif ($cands.Count -gt 1) {
        if ($interactive) {
            Write-Host "检测到多个局域网网卡 IP，请选择和手机在同一 Wi-Fi/局域网的那个：" -ForegroundColor Cyan
            for ($i = 0; $i -lt $cands.Count; $i++) {
                $idx = $i + 1
                Write-Host ("  [{0}] {1}  ({2})" -f $idx, $cands[$i].IP, $cands[$i].Interface) -ForegroundColor White
            }
            $pick = (Read-Host "请输入序号 [1-$($cands.Count)]（直接回车默认 1）").Trim()
            $pickIdx = 1
            if ($pick -match '^\d+$') {
                $n = [int]$pick
                if ($n -ge 1 -and $n -le $cands.Count) { $pickIdx = $n }
            }
            $selectedIp = $cands[$pickIdx - 1].IP
        } else {
            $selectedIp = $cands[0].IP
        }
        Write-Ok "已选择局域网 IP：$selectedIp"
    } else {
        Write-Warn "未自动检测到局域网私有 IP（192.168.x.x / 10.x.x.x / 172.16-31.x.x）。"
        if ($interactive) {
            while ($true) {
                $manualIp = (Read-Host "请确认电脑已连 Wi-Fi/网线，可手动输入电脑私有局域网 IP（输入 b 返回）").Trim()
                if ($manualIp -eq 'b' -or $manualIp -eq 'B') { return 'back' }
                if (Test-PrivateIPv4 $manualIp) {
                    $selectedIp = $manualIp
                    break
                }
                Write-Warn "输入不是合法的私有局域网 IPv4（如 192.168.1.100 或 10.0.0.5），请重新输入。"
            }
        }
    }

    # Bind 0.0.0.0 so local hooks (127.0.0.1) and LAN DHCP IP both work; --allow-lan still blocks public IPs.
    # Default to Token authentication; only disable auth if -NoAuth is explicitly passed.
    $webArgs = "web --bind 0.0.0.0 --port $Port --allow-lan"
    if ($NoAuth) { $webArgs += ' --no-auth' }
    [void](Register-AndStartService -exePath $exePath -webArgs $webArgs -listenDesc "局域网 0.0.0.0:$Port（仅放行私有局域网）")
    [void](Ensure-IFlyTermFirewallRule -targetPort $Port)

    if (-not $DryRun) {
        Write-Step "生成局域网直连信息与手机扫码二维码"
        $pairArgs = @('pair', '--direct', '--port', "$Port")
        if ($UseHttps) { $pairArgs += '--https' }
        if ($selectedIp) { $pairArgs += @('--ip', $selectedIp) }
        $prevEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            $testJson = (& $exePath pair --direct --port $Port --json 2>$null) -join "`n"
            $supportsDirect = ($LASTEXITCODE -eq 0 -and $testJson -match '"selected_ip"')
        } finally {
            $ErrorActionPreference = $prevEAP
        }
        if ($supportsDirect) {
            $prevEAP2 = $ErrorActionPreference
            $ErrorActionPreference = 'Continue'
            try {
                & $exePath @pairArgs | Out-Host
                $pairRc = $LASTEXITCODE
            } finally {
                $ErrorActionPreference = $prevEAP2
            }
            if ($pairRc -ne 0) {
                Write-Warn "生成局域网直连二维码返回异常 (exit=$pairRc)，请检查上方提示。"
            } elseif ($interactive) {
                [void](Read-Host "扫码配对完成后按回车继续查看后续指引")
            }
        } else {
            Write-Warn "当前安装的 iflyterm 版本较旧，暂不支持局域网直连（需要 v0.7.1+）。请升级后重试：iflyterm upgrade"
            if ($selectedIp) {
                Write-Host "  局域网地址：http://${selectedIp}:${Port}" -ForegroundColor Yellow
            }
        }
    }
    return 'done'
}

# ============================================================================
# 主流程开始
# ============================================================================
Write-Host "==========================================================" -ForegroundColor Cyan
Write-Host "  iFlyTerm Windows 全自动一键安装与引导向导" -ForegroundColor White
Write-Host "==========================================================" -ForegroundColor Cyan
if ($DryRun) { Write-Warn "当前处于 -DryRun 演练模式，不会修改系统文件、计划任务或防火墙。" }

$tempDownloadRoot = ''
$downloadedApkName = ''
$downloadedBundleDir = ''

try {
    # ------------------------------------------------------------------------
    # 1. 解析、自动下载并安装 iflyterm.exe
    # ------------------------------------------------------------------------
    Write-Step "1/4 获取并安装 iFlyTerm 到 $InstallDir"
    if (-not $BinaryPath) {
        $candidates = @()
        if ($repoRoot) {
            $candidates += @(
                (Join-Path $repoRoot 'iflyterm.exe'),
                (Join-Path $repoRoot 'tailterm.exe'),
                (Join-Path $repoRoot 'wt-mirror.exe')
            )
        }
        if ($scriptDir) {
            $candidates += @(
                (Join-Path $scriptDir 'iflyterm.exe'),
                (Join-Path $scriptDir 'tailterm.exe'),
                (Join-Path $scriptDir 'wt-mirror.exe')
            )
        }
        foreach ($c in $candidates) {
            if ($c -and (Test-Path $c)) { $BinaryPath = $c; break }
        }
    }

    if ((-not $BinaryPath) -or (-not (Test-Path $BinaryPath))) {
        $goCmd = Get-Command go -ErrorAction SilentlyContinue
        if ($repoRoot -and $goCmd -and (Test-Path (Join-Path $repoRoot 'go.mod')) -and (-not $ForceDownload)) {
            Write-Info "检测到源码目录，正在从源码编译 iflyterm.exe..."
            if (-not $DryRun) {
                $builtExe = Join-Path $repoRoot 'iflyterm.exe'
                $prevEAP = $ErrorActionPreference
                $ErrorActionPreference = 'Continue'
                try {
                    & go -C $repoRoot build -trimpath -ldflags '-s -w' -o $builtExe .
                    $goBuildRc = $LASTEXITCODE
                } finally {
                    $ErrorActionPreference = $prevEAP
                }
                if ($goBuildRc -ne 0) { throw "go build 失败 (exit=$goBuildRc)" }
                $BinaryPath = $builtExe
            } else {
                $BinaryPath = Join-Path $repoRoot 'iflyterm.exe'
            }
        } elseif ($DryRun) {
            Write-Ok "[DryRun] 将自动下载最新 Windows 正式版并校验完整性"
            $BinaryPath = Join-Path $InstallDir 'iflyterm.exe'
        } else {
            $dl = Download-LatestWindowsBundle -targetVersion $Version
            $BinaryPath = $dl.ExePath
            $downloadedBundleDir = $dl.ExtractDir
            $downloadedApkName = $dl.ApkName
            $tempDownloadRoot = $dl.TempRoot
        }
    }

    $installedExe = Join-Path $InstallDir 'iflyterm.exe'
    $resolvedBinaryPath = [System.IO.Path]::GetFullPath($BinaryPath)
    $resolvedInstalledExe = [System.IO.Path]::GetFullPath($installedExe)
    $isSameBinary = ($resolvedBinaryPath -ieq $resolvedInstalledExe)

    if (-not $DryRun) {
        $prevEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            $smokeOut = & $resolvedBinaryPath --version 2>&1
            $smokeRc = $LASTEXITCODE
        } finally {
            $ErrorActionPreference = $prevEAP
        }
        if ($smokeRc -ne 0) {
            throw "待安装的程序启动自检失败 (exit=$smokeRc): $smokeOut"
        }

        New-Item -ItemType Directory -Path $InstallDir -Force | Out-Null
        Stop-ExistingWebDaemons $installedExe

        if ((Test-Path $installedExe) -and (-not $isSameBinary)) {
            try {
                Remove-Item $installedExe -Force -ErrorAction Stop
            } catch {
                Rename-Item $installedExe "$installedExe.old.$(Get-Date -Format 'yyyyMMddHHmmss')" -Force
            }
        }
        if (-not $isSameBinary) {
            Copy-Item $resolvedBinaryPath $installedExe -Force
        }

        # Automatically prune older .old/.prev backup binaries (keep at most the single newest previous version per exe).
        foreach ($exeBase in @('iflyterm.exe', 'wt-mirror.exe')) {
            $esc = [regex]::Escape($exeBase)
            $backups = @(Get-ChildItem -LiteralPath $InstallDir -File -ErrorAction SilentlyContinue | Where-Object {
                (-not ($_.Attributes -band [System.IO.FileAttributes]::ReparsePoint)) -and ($_.Name -imatch "^${esc}\.(old|prev)([.-].*)?$")
            } | Sort-Object LastWriteTimeUtc, Name -Descending)
            if ($backups.Count -gt 1) {
                foreach ($stale in ($backups | Select-Object -Skip 1)) {
                    Remove-Item -LiteralPath $stale.FullName -Force -ErrorAction SilentlyContinue
                }
            }
        }

        # Copy companion scripts (uninstall.ps1 / install.ps1) into InstallDir\scripts so one-liner users can always uninstall cleanly.
        $srcScriptsDir = ''
        if ($downloadedBundleDir -and (Test-Path (Join-Path $downloadedBundleDir 'scripts'))) {
            $srcScriptsDir = Join-Path $downloadedBundleDir 'scripts'
        } elseif ($scriptDir -and (Test-Path (Join-Path $scriptDir 'uninstall.ps1'))) {
            $srcScriptsDir = $scriptDir
        }
        if ($srcScriptsDir) {
            $dstScriptsDir = Join-Path $InstallDir 'scripts'
            if (([System.IO.Path]::GetFullPath($srcScriptsDir).TrimEnd('\')) -ine ([System.IO.Path]::GetFullPath($dstScriptsDir).TrimEnd('\'))) {
                New-Item -ItemType Directory -Path $dstScriptsDir -Force | Out-Null
                foreach ($sf in @('install.ps1', 'uninstall.ps1')) {
                    $sp = Join-Path $srcScriptsDir $sf
                    if (Test-Path $sp) { Copy-Item $sp (Join-Path $dstScriptsDir $sf) -Force }
                }
            }
        }

        # Add InstallDir to User PATH idempotently (and clean legacy TailTerm path when migrating).
        $legacyDir = Join-Path $env:LOCALAPPDATA 'TailTerm'
        $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
        $parts = @($userPath -split ';' | Where-Object { $_ -ne '' })
        $filtered = @($parts | Where-Object {
            ($_.TrimEnd('\') -ine $legacyDir.TrimEnd('\')) -or ($InstallDir.TrimEnd('\') -ieq $legacyDir.TrimEnd('\'))
        })
        if (-not ($filtered | Where-Object { $_.TrimEnd('\') -ieq $InstallDir.TrimEnd('\') })) {
            $filtered = @($filtered) + $InstallDir
        }
        $newPath = $filtered -join ';'
        if ($newPath -ne $userPath) {
            [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
            Write-Ok "已自动加入用户 PATH：$InstallDir"
        }
        if (-not (($env:Path -split ';') | Where-Object { $_.TrimEnd('\') -ieq $InstallDir.TrimEnd('\') })) {
            $env:Path = "$InstallDir;$env:Path"
        }
        if ($DefaultCwd) {
            [Environment]::SetEnvironmentVariable('WT_MIRROR_DEFAULT_CWD', $DefaultCwd, 'User')
        }
    }
    Write-Ok "安装路径：$installedExe"

    # Load previous manifest for clean uninstall tracking
    $prevManifest = $null
    if (Test-Path $manifestPath) {
        try { $prevManifest = (Get-Content $manifestPath -Raw -Encoding UTF8) | ConvertFrom-Json } catch {}
    }
    $legacyManifestPath = Join-Path (Join-Path $env:LOCALAPPDATA 'TailTerm') 'install-manifest.json'
    if (-not $prevManifest -and (Test-Path $legacyManifestPath)) {
        try { $prevManifest = (Get-Content $legacyManifestPath -Raw -Encoding UTF8) | ConvertFrom-Json } catch {}
    }
    $manifest = [ordered]@{
        installed_at    = (Get-Date).ToString('o')
        install_dir     = $InstallDir
        exe_path        = $installedExe
        port            = $Port
        task_name       = $taskName
        wt_settings     = ''
        wt_profile_guid = ''
        wt_orig_cmdline = if ($prevManifest) { $prevManifest.wt_orig_cmdline } else { $null }
        wt_had_cmdline  = if ($prevManifest) { [bool]$prevManifest.wt_had_cmdline } else { $false }
        hook_script     = ''
        hooks_json      = ''
    }

    # ------------------------------------------------------------------------
    # 2. 配置 Windows Terminal 透明镜像包壳
    # ------------------------------------------------------------------------
    Write-Step "2/4 配置 Windows Terminal 透明镜像"
    if ($SkipTerminalConfig) {
        Write-Warn "已指定 -SkipTerminalConfig，跳过 Windows Terminal 配置。"
    } else {
        $wtCandidates = @(
            (Join-Path $env:LOCALAPPDATA 'Packages\Microsoft.WindowsTerminal_8wekyb3d8bbwe\LocalState\settings.json'),
            (Join-Path $env:LOCALAPPDATA 'Packages\Microsoft.WindowsTerminalPreview_8wekyb3d8bbwe\LocalState\settings.json'),
            (Join-Path $env:LOCALAPPDATA 'Microsoft\Windows Terminal\settings.json')
        )
        $wtSettings = $wtCandidates | Where-Object { Test-Path $_ } | Select-Object -First 1
        if (-not $wtSettings) {
            Write-Warn "未检测到 Windows Terminal，跳过自动包壳（仍可在手机新建对话或手动执行 iflyterm run）。"
        } else {
            $rawJson = Get-Content $wtSettings -Raw -Encoding UTF8
            $cleanJson = [regex]::Replace($rawJson, '(?m)^\s*//.*$', '')
            try {
                $cfg = $cleanJson | ConvertFrom-Json
                $defGuid = $cfg.defaultProfile
                $prof = $cfg.profiles.list | Where-Object { $_.guid -eq $defGuid } | Select-Object -First 1
                if (-not $prof) { $prof = $cfg.profiles.list | Select-Object -First 1 }
                if ($prof) {
                    $curCmd = if ($prof.PSObject.Properties['commandline']) { [string]$prof.commandline } else { '' }
                    $manifest.wt_settings = $wtSettings
                    $manifest.wt_profile_guid = [string]$prof.guid
                    if ($curCmd -match 'iflyterm\.exe"?\s+run') {
                        Write-Ok "Windows Terminal 默认终端已配置过 iFlyTerm，跳过重复设置。"
                    } elseif ($curCmd -match '(tailterm|wt-mirror)\.exe"?\s+run\s+--\s*(.+)$') {
                        $innerShell = $Matches[2].Trim()
                        $wrappedCmd = "`"$installedExe`" run -- $innerShell"
                        if (-not $prevManifest) {
                            $manifest.wt_had_cmdline = $true
                            $manifest.wt_orig_cmdline = $innerShell
                        }
                        if (-not $DryRun) {
                            $bakPath = "$wtSettings.iflyterm.bak.$(Get-Date -Format 'yyyyMMddHHmmss')"
                            Copy-Item $wtSettings $bakPath -Force
                            $prof.commandline = $wrappedCmd
                            ($cfg | ConvertTo-Json -Depth 20) | Set-Content -Path $wtSettings -Encoding UTF8
                            ($manifest | ConvertTo-Json -Depth 8) | Set-Content -Path $manifestPath -Encoding UTF8
                            Write-Ok "已升级旧版终端包装（原配置已备份至 $bakPath）"
                        } else {
                            Write-Ok "[DryRun] 将迁移 $wtSettings -> $wrappedCmd"
                        }
                    } else {
                        $pwshExe = (Get-Command pwsh.exe -ErrorAction SilentlyContinue).Source
                        if (-not $pwshExe) { $pwshExe = 'powershell.exe' }
                        $innerShell = if ($curCmd) { $curCmd } else { $pwshExe }
                        $wrappedCmd = "`"$installedExe`" run -- $innerShell"
                        $manifest.wt_had_cmdline = [bool]$prof.PSObject.Properties['commandline']
                        $manifest.wt_orig_cmdline = $curCmd
                        if (-not $DryRun) {
                            $bakPath = "$wtSettings.wt-mirror.bak.$(Get-Date -Format 'yyyyMMddHHmmss')"
                            Copy-Item $wtSettings $bakPath -Force
                            if ($prof.PSObject.Properties['commandline']) {
                                $prof.commandline = $wrappedCmd
                            } else {
                                $prof | Add-Member -NotePropertyName 'commandline' -NotePropertyValue $wrappedCmd
                            }
                            ($cfg | ConvertTo-Json -Depth 20) | Set-Content -Path $wtSettings -Encoding UTF8
                            ($manifest | ConvertTo-Json -Depth 8) | Set-Content -Path $manifestPath -Encoding UTF8
                            Write-Ok "已备份并配置默认终端透明同步（可由 uninstall.ps1 一键还原）"
                        } else {
                            Write-Ok "[DryRun] 将更新 $wtSettings (guid=$($prof.guid)) -> $wrappedCmd"
                        }
                    }
                }
            } catch {
                Write-Warn "解析 Windows Terminal settings.json 失败：$($_.Exception.Message)，跳过自动修改。"
            }
        }
    }

    # ------------------------------------------------------------------------
    # 3. 安装 AI CLI 会话状态 Hook
    # ------------------------------------------------------------------------
    Write-Step "3/4 配置 AI CLI 会话感知 Hook"
    $agyDir = Join-Path $env:USERPROFILE '.gemini\antigravity-cli'
    $agyConfigDir = Join-Path $env:USERPROFILE '.gemini\config'
    $claudeDir = Join-Path $env:USERPROFILE '.claude'
    $hasAgy = (Test-Path $agyDir) -or (Test-Path $agyConfigDir)
    if ($SkipHook -or ((-not $hasAgy) -and (-not (Test-Path $claudeDir)))) {
        Write-Info "未检测到 Antigravity / Claude Code 目录（或已跳过），跳过 Hook 安装。"
    } else {
        $hooksJson = Join-Path $agyConfigDir 'hooks.json'
        $manifest.hook_script = ''
        $manifest.hooks_json = if ($hasAgy) { $hooksJson } else { '' }
        if (-not $DryRun) {
            & $installedExe hook install --port $Port | Out-Host
            if ($LASTEXITCODE -eq 0) {
                Write-Ok "已自动安装 AI CLI 会话状态 Hook (port=$Port)"
            } else {
                Write-Warn "Hook 安装未完全成功，可稍后手动运行: `"$installedExe`" hook install --port $Port"
            }
        } else {
            Write-Ok "[DryRun] 将执行 `"$installedExe`" hook install --port $Port"
        }
    }

    if (-not $DryRun) {
        ($manifest | ConvertTo-Json -Depth 8) | Set-Content -Path $manifestPath -Encoding UTF8
    }

    # ------------------------------------------------------------------------
    # 4. 选择连接方式、配置后台服务与防火墙并输出手机扫码二维码
    # ------------------------------------------------------------------------
    Write-Step "4/4 配置手机连接方式"

    $canInteract = [Environment]::UserInteractive -and (-not $NonInteractive) -and (-not $DryRun)
    try { if ([Console]::IsInputRedirected) { $canInteract = $false } } catch {}

    $effectiveMode = $Mode
    if (-not $effectiveMode) {
        if ($Pair -or $Invite) {
            $effectiveMode = 'relay'
        } elseif ($AllowLan) {
            $effectiveMode = 'lan'
        } elseif ($Bind -or $NoAuth -or (-not $canInteract)) {
            $effectiveMode = 'none'
        } else {
            $effectiveMode = 'interactive'
        }
    }

    if ($effectiveMode -eq 'interactive') {
        while ($true) {
            Write-Host ""
            Write-Host "==========================================================" -ForegroundColor Cyan
            Write-Host "  请选择手机连接这台电脑的方式（输入数字后按回车）" -ForegroundColor White
            Write-Host "==========================================================" -ForegroundColor Cyan
            Write-Host ""
            Write-Host "  [1] 官方公网加密中转（最省心，推荐）" -ForegroundColor Green
            Write-Host "      · 简介：出门用 4G/5G 也能随时连电脑，全程端到端加密" -ForegroundColor Gray
            Write-Host "      · 依赖：无需配网络和防火墙；首次用邀请码或自助领取通行证" -ForegroundColor Gray
            Write-Host ""
            Write-Host "  [2] Tailscale 组网（不走中转，出门也能直连）" -ForegroundColor Yellow
            Write-Host "      · 简介：4G/5G 跨网直连电脑，流量完全不经过第三方中转" -ForegroundColor Gray
            Write-Host "      · 依赖：电脑需安装并登录免费 Tailscale（手机 App 已内置，免装）" -ForegroundColor Gray
            Write-Host ""
            Write-Host "  [3] 局域网直连（不走中转，零账号依赖）" -ForegroundColor White
            Write-Host "      · 简介：延迟最低，不需要任何账号或第三方软件（仅建议家庭/可信私网）" -ForegroundColor Gray
            Write-Host "      · 依赖：手机和电脑必须在同一个 Wi-Fi / 内网下" -ForegroundColor Gray
            Write-Host ""
            Write-Host "  [0] 暂不配对（仅启动本机服务，稍后再配对）" -ForegroundColor DarkGray
            Write-Host ""
            $choice = (Read-Host "请输入选项 [1/2/3/0]（直接回车默认 1）").Trim()
            if ($choice -eq '') { $choice = '1' }

            $res = 'done'
            switch ($choice) {
                '1' { $res = Invoke-RelaySetupFlow -exePath $installedExe -inviteCode $Invite -interactive $true }
                '2' { $res = Invoke-TailscaleSetupFlow -exePath $installedExe -interactive $true }
                '3' { $res = Invoke-LanSetupFlow -exePath $installedExe -interactive $true }
                '0' {
                    $webArgs = "web --bind 127.0.0.1 --port $Port"
                    if ($NoAuth) { $webArgs += ' --no-auth' }
                    [void](Register-AndStartService -exePath $installedExe -webArgs $webArgs -listenDesc "仅本机 127.0.0.1:$Port")
                    $res = 'done'
                }
                default {
                    Write-Warn "无效选项：$choice，请输入 1、2、3 或 0。"
                    $res = 'back'
                }
            }
            if ($res -ne 'back') { break }
        }
    } elseif ($effectiveMode -eq 'relay') {
        [void](Invoke-RelaySetupFlow -exePath $installedExe -inviteCode $Invite -interactive $canInteract)
    } elseif ($effectiveMode -eq 'tailscale') {
        [void](Invoke-TailscaleSetupFlow -exePath $installedExe -interactive $canInteract)
    } elseif ($effectiveMode -eq 'lan') {
        [void](Invoke-LanSetupFlow -exePath $installedExe -interactive $canInteract)
    } else {
        $bindAddr = if ($Bind) { $Bind } else { '127.0.0.1' }
        $webArgs = if ($bindAddr -eq 'auto') { "web --port $Port" } else { "web --bind $bindAddr --port $Port" }
        if ($NoAuth) { $webArgs += ' --no-auth' }
        if ($AllowLan) { $webArgs += ' --allow-lan' }
        [void](Register-AndStartService -exePath $installedExe -webArgs $webArgs -listenDesc "${bindAddr}:${Port}")
        if ($bindAddr -ne '127.0.0.1' -and $bindAddr -ne 'localhost') {
            [void](Ensure-IFlyTermFirewallRule -targetPort $Port)
        }
    }

    # ------------------------------------------------------------------------
    # 收尾提示
    # ------------------------------------------------------------------------
    Write-Host ""
    Write-Host "==========================================================" -ForegroundColor Green
    Write-Host "  全部就绪！你可以在浏览器或手机 App 中继续对话：" -ForegroundColor White
    Write-Host "==========================================================" -ForegroundColor Green
    $webUrlLines = @()
    if (-not $DryRun) {
        $prevUrlEAP = $ErrorActionPreference
        $ErrorActionPreference = 'Continue'
        try {
            $rawUrls = & $installedExe url --no-token 2>$null
            if ($LASTEXITCODE -eq 0 -and $rawUrls) {
                $webUrlLines = @($rawUrls | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
            }
        } catch {} finally {
            $global:LASTEXITCODE = 0
            $ErrorActionPreference = $prevUrlEAP
        }
    }
    if ($webUrlLines.Count -gt 0) {
        Write-Host "  在浏览器中继续对话（免装手机 App 也可直接使用）：" -ForegroundColor Cyan
        foreach ($ln in $webUrlLines) {
            Write-Host "  $ln" -ForegroundColor White
        }
        Write-Host "    一键打开浏览器：iflyterm url --open" -ForegroundColor Gray
        Write-Host ""
    } else {
        Write-Host "  浏览器对话模式（免装 App）：运行 iflyterm url 查看链接，或 iflyterm url --open 一键打开" -ForegroundColor Cyan
        Write-Host ""
    }
    if ($downloadedApkName) {
        Write-Host "  1. 还没装手机 App？下载安装 APK：$apkPortalUrl/$downloadedApkName" -ForegroundColor Yellow
    } else {
        Write-Host "  1. 还没装手机 App？前往下载最新版 APK：$apkPortalUrl" -ForegroundColor Yellow
    }
    Write-Host "  2. 请重新打开一个终端窗口（新开的终端才会自动同步到浏览器与手机）" -ForegroundColor White
    Write-Host ""
    Write-Host "  后台服务管理（已无窗口静默运行，关掉当前终端也不会停服务）：" -ForegroundColor Cyan
    Write-Host "    查看链接/打开： iflyterm url  /  iflyterm url --open" -ForegroundColor Gray
    Write-Host "    查看状态：      iflyterm web-daemon status" -ForegroundColor Gray
    Write-Host "    停止/关闭服务： iflyterm web-daemon stop" -ForegroundColor Gray
    Write-Host "    重新启动服务：  iflyterm web-daemon stop; Start-ScheduledTask -TaskName '$taskName'" -ForegroundColor Gray
    Write-Host "    禁用开机自启：  Disable-ScheduledTask -TaskName '$taskName'" -ForegroundColor Gray
    Write-Host "    一键无痕卸载：  & `"$InstallDir\scripts\uninstall.ps1`"" -ForegroundColor Gray
    Write-Host "    彻底清除数据：  & `"$InstallDir\scripts\uninstall.ps1`" -PurgeState" -ForegroundColor Gray
    Write-Host ""
    Write-Host "  重新扫码 / 切换方式：" -ForegroundColor Cyan
    Write-Host "    iflyterm pair --relay --wait   # 官方公网加密中转扫码" -ForegroundColor Gray
    Write-Host "    iflyterm pair                  # Tailscale 组网扫码" -ForegroundColor Gray
    Write-Host "    iflyterm pair --direct         # 局域网直连扫码" -ForegroundColor Gray
    Write-Host "==========================================================" -ForegroundColor Green
} finally {
    if ($tempDownloadRoot -and (Test-Path $tempDownloadRoot)) {
        Remove-Item $tempDownloadRoot -Recurse -Force -ErrorAction SilentlyContinue
    }
    $ErrorActionPreference = $origErrorActionPreference
}
