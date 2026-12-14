import 'package:flutter/material.dart';

import '../models/airclip_models.dart';
import '../theme/airclip_theme.dart';
import '../widgets/fl_card.dart';

class DashboardPage extends StatelessWidget {
  const DashboardPage({
    super.key,
    required this.config,
    required this.devices,
    required this.lastProbe,
    required this.probing,
    required this.receiverState,
    required this.syncingClipboard,
    required this.onProbe,
    required this.onToggleLiveReceiver,
    required this.onSyncClipboard,
    required this.onSelectDefaultTarget,
    required this.onToggleAskWhenMultiple,
    required this.onSendClipboardText,
    required this.onPickMedia,
    required this.onPickFiles,
    required this.onOpenPairing,
    this.lastRecord,
  });

  final AirClipConfig config;
  final List<DeviceInfo> devices;
  final ProbeSummary? lastProbe;
  final bool probing;
  final ReceiverState receiverState;
  final bool syncingClipboard;
  final TransferRecord? lastRecord;
  final VoidCallback onProbe;
  final VoidCallback onToggleLiveReceiver;
  final VoidCallback onSyncClipboard;
  final ValueChanged<DeviceInfo> onSelectDefaultTarget;
  final ValueChanged<bool> onToggleAskWhenMultiple;
  final VoidCallback onSendClipboardText;
  final VoidCallback onPickMedia;
  final VoidCallback onPickFiles;
  final VoidCallback onOpenPairing;

  DeviceInfo? get _activeTarget {
    if (devices.isEmpty) return null;
    if (config.defaultTargetId.isNotEmpty) {
      for (final d in devices) {
        if (d.deviceId == config.defaultTargetId) return d;
      }
    }
    for (final d in devices) {
      if (d.lanReachable) return d;
    }
    for (final d in devices) {
      if (d.online) return d;
    }
    return devices.first;
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final target = _activeTarget;

    return RefreshIndicator(
      onRefresh: () async => onProbe(),
      child: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 28),
        children: [
          // Top branding strip
          Padding(
            padding: const EdgeInsets.fromLTRB(4, 6, 4, 16),
            child: Row(
              children: [
                Container(
                  width: 38,
                  height: 38,
                  decoration: BoxDecoration(
                    color: scheme.primaryContainer,
                    borderRadius: BorderRadius.circular(13),
                  ),
                  child: Icon(
                    Icons.bolt_rounded,
                    color: scheme.onPrimaryContainer,
                    size: 22,
                  ),
                ),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        'AirClip',
                        style: TextStyle(
                          fontSize: 22,
                          fontWeight: FontWeight.w800,
                          letterSpacing: -0.4,
                          color: scheme.onSurface,
                        ),
                      ),
                      Text(
                        '本机：${config.deviceName}',
                        style: TextStyle(
                          fontSize: 12.5,
                          color: scheme.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
                StatusPill(
                  label: (receiverState.running || config.clipboardSyncEnabled)
                      ? '实时同步中'
                      : '零后台功耗',
                  color: (receiverState.running || config.clipboardSyncEnabled)
                      ? AirClipTheme.lanGreen
                      : scheme.primary,
                  icon: (receiverState.running || config.clipboardSyncEnabled)
                      ? Icons.sensors_rounded
                      : Icons.eco_rounded,
                  compact: true,
                ),
              ],
            ),
          ),

          // Hero Status Card (FlClash-style big tonal card)
          _buildHeroCard(context, target),
          const SizedBox(height: 12),

          // v1.1 Sleek 2-card Control Row: Live Receiver Toggle + 1-Tap Clipboard Sync
          _buildReceiverControlRow(context),
          const SizedBox(height: 20),

          // Quick Actions Strip
          const SectionHeader(title: '快速发送（原生零拷贝流式引擎）'),
          Row(
            children: [
              Expanded(
                child: _QuickActionTile(
                  icon: Icons.content_paste_go_rounded,
                  label: '剪贴板文本',
                  sub: '即时发送',
                  accent: scheme.primary,
                  onTap: onSendClipboardText,
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: _QuickActionTile(
                  icon: Icons.photo_library_rounded,
                  label: '图片 / 视频',
                  sub: '支持多选原图',
                  accent: AirClipTheme.lanGreen,
                  onTap: onPickMedia,
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: _QuickActionTile(
                  icon: Icons.folder_open_rounded,
                  label: '任意文件',
                  sub: '流式不占内存',
                  accent: AirClipTheme.relayBlue,
                  onTap: onPickFiles,
                ),
              ),
            ],
          ),
          const SizedBox(height: 22),

          // Target Devices Section
          SectionHeader(
            title: '目标设备 (${devices.length})',
            trailing: devices.isNotEmpty
                ? Text(
                    '点击设为默认目标',
                    style: TextStyle(
                      fontSize: 12,
                      color: scheme.onSurfaceVariant,
                    ),
                  )
                : null,
          ),
          if (devices.isEmpty)
            _buildEmptyDevicesCard(context)
          else
            _buildDeviceGrid(context),

          const SizedBox(height: 12),

          // Multi-device share policy toggle
          FlCard(
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 10),
            child: Row(
              children: [
                Container(
                  width: 38,
                  height: 38,
                  decoration: BoxDecoration(
                    color: scheme.secondaryContainer.withValues(alpha: 0.7),
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Icon(
                    Icons.devices_other_rounded,
                    size: 20,
                    color: scheme.onSecondaryContainer,
                  ),
                ),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        '≥3 台设备时每次分享询问',
                        style: TextStyle(
                          fontSize: 14.5,
                          fontWeight: FontWeight.w600,
                          color: scheme.onSurface,
                        ),
                      ),
                      const SizedBox(height: 2),
                      Text(
                        '关闭后系统分享将直接发往默认目标设备',
                        style: TextStyle(
                          fontSize: 12,
                          color: scheme.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
                Switch(
                  value: config.askWhenMultiple,
                  onChanged: onToggleAskWhenMultiple,
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }

  Widget _buildReceiverControlRow(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    final active = receiverState.running || config.clipboardSyncEnabled;

    final liveSub = active
        ? (receiverState.lanAddr.isNotEmpty
            ? receiverState.lanAddr
            : (receiverState.wsConnected ? '公网信令在线 · 省电保活' : '正在初始化通道...'))
        : '省电休眠中 · 可选开启';

    return Row(
      children: [
        // Left card: Bundled Live Receiver + Incremental Clipboard Sync toggle
        Expanded(
          child: FlCard(
            padding: const EdgeInsets.all(15),
            borderRadius: 22,
            color: active
                ? Color.alphaBlend(
                    AirClipTheme.lanGreen
                        .withValues(alpha: isDark ? 0.18 : 0.10),
                    scheme.surfaceContainerLow,
                  )
                : scheme.surfaceContainerLow,
            borderColor: active
                ? AirClipTheme.lanGreen.withValues(alpha: isDark ? 0.55 : 0.45)
                : null,
            borderWidth: active ? 1.4 : 1,
            onTap: onToggleLiveReceiver,
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Container(
                      width: 36,
                      height: 36,
                      decoration: BoxDecoration(
                        color: (active
                                ? AirClipTheme.lanGreen
                                : scheme.outlineVariant)
                            .withValues(alpha: isDark ? 0.24 : 0.16),
                        borderRadius: BorderRadius.circular(12),
                      ),
                      child: Icon(
                        active
                            ? Icons.sensors_rounded
                            : Icons.power_settings_new_rounded,
                        size: 20,
                        color: active
                            ? AirClipTheme.lanGreen
                            : scheme.onSurfaceVariant,
                      ),
                    ),
                    const Spacer(),
                    _PulseStatusDot(active: active),
                  ],
                ),
                const SizedBox(height: 12),
                Text(
                  active ? '实时同步已开启' : '实时接收与同步',
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: 14.5,
                    fontWeight: FontWeight.w700,
                    color: scheme.onSurface,
                  ),
                ),
                const SizedBox(height: 3),
                Text(
                  liveSub,
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: 11.5,
                    fontWeight: active ? FontWeight.w600 : FontWeight.w500,
                    color: active
                        ? AirClipTheme.lanGreen
                        : scheme.onSurfaceVariant,
                  ),
                ),
              ],
            ),
          ),
        ),
        const SizedBox(width: 10),
        // Right card: 1-tap incremental clipboard sync (bundled with Live Receiver)
        Expanded(
          child: FlCard(
            padding: const EdgeInsets.all(15),
            borderRadius: 22,
            color: active
                ? Color.alphaBlend(
                    AirClipTheme.clipboardPurple
                        .withValues(alpha: isDark ? 0.12 : 0.06),
                    scheme.surfaceContainerLow,
                  )
                : scheme.surfaceContainerLow,
            borderColor: active
                ? AirClipTheme.clipboardPurple
                    .withValues(alpha: isDark ? 0.34 : 0.24)
                : null,
            onTap: syncingClipboard
                ? null
                : (active ? onSyncClipboard : onToggleLiveReceiver),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Container(
                      width: 36,
                      height: 36,
                      decoration: BoxDecoration(
                        color: (active
                                ? AirClipTheme.clipboardPurple
                                : scheme.outlineVariant)
                            .withValues(alpha: isDark ? 0.24 : 0.14),
                        borderRadius: BorderRadius.circular(12),
                      ),
                      child: syncingClipboard
                          ? const Padding(
                              padding: EdgeInsets.all(9),
                              child: CircularProgressIndicator(
                                strokeWidth: 2,
                                color: AirClipTheme.clipboardPurple,
                              ),
                            )
                          : Icon(
                              active
                                  ? Icons.sync_rounded
                                  : Icons.sync_disabled_rounded,
                              size: 20,
                              color: active
                                  ? AirClipTheme.clipboardPurple
                                  : scheme.onSurfaceVariant,
                            ),
                    ),
                    const Spacer(),
                    StatusPill(
                      label: active ? '增量' : '可选',
                      color: active
                          ? AirClipTheme.clipboardPurple
                          : scheme.outline,
                      showDot: false,
                      compact: true,
                    ),
                  ],
                ),
                const SizedBox(height: 12),
                Text(
                  syncingClipboard
                      ? '正在同步...'
                      : (active ? '同步剪贴板' : '剪贴板同步已关'),
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: 14.5,
                    fontWeight: FontWeight.w700,
                    color: active ? scheme.onSurface : scheme.onSurfaceVariant,
                  ),
                ),
                const SizedBox(height: 3),
                Text(
                  active ? '仅同步新增变化' : '开启实时接收后可用',
                  maxLines: 1,
                  overflow: TextOverflow.ellipsis,
                  style: TextStyle(
                    fontSize: 11.5,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
              ],
            ),
          ),
        ),
      ],
    );
  }

  Widget _buildHeroCard(BuildContext context, DeviceInfo? target) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    final Color statusColor;
    final String statusLabel;
    final String headline;
    final String detail;

    if (!config.isConfigured) {
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = '未配对';
      headline = '扫码直连电脑（无需服务器）';
      detail = '打开电脑端 AirClip 右键「显示配对二维码」，扫码即可同一 Wi-Fi 极速直传，也可在设置里填入自建服务器跨网使用';
    } else if (target != null && target.lanReachable) {
      statusColor = AirClipTheme.lanGreen;
      statusLabel = config.isPureLanMode ? '纯局域网直连' : '局域网直连就绪';
      headline = target.name;
      detail = config.isPureLanMode
          ? '同 Wi-Fi 免服务器直连已就绪 (${target.lanLatencyMs}ms) · TLS 指纹加密 + UDP 自动发现'
          : '局域网 HTTPS 证书指纹已验证 (${target.lanLatencyMs}ms) · 优先局域网极速直传';
    } else if (!config.isPureLanMode &&
        (lastProbe?.vpsReachable == true || (target != null && target.online))) {
      statusColor = AirClipTheme.p2pTeal;
      statusLabel = 'P2P 国内直连就绪';
      headline = target?.name ?? '公网极速通道就绪';
      detail = lastProbe != null && lastProbe!.vpsLatencyMs >= 0
          ? '信令在线 (${lastProbe!.vpsLatencyMs}ms) · 自动按 LAN → P2P 国内直连 → 多路并发中转路由'
          : '已连接公网信令 · 传输时优先尝试局域网与 P2P 国内直连';
    } else if (config.isPureLanMode) {
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = '纯局域网待探测';
      headline = target?.name ?? '同一 Wi-Fi 自动发现';
      detail = '请确认手机与电脑在同一 Wi-Fi 且电脑端 AirClip 正在运行，点「检测连接」自动发现局域网设备';
    } else {
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = '待探测 / 离线';
      headline = target?.name ?? '点击检测连接';
      detail = lastProbe?.vpsError ?? '点击右侧「检测连接」刷新设备状态与局域网延迟';
    }

    return FlCard(
      padding: const EdgeInsets.all(20),
      borderRadius: 24,
      color: isDark
          ? scheme.surfaceContainer
          : Color.alphaBlend(
              scheme.primary.withValues(alpha: 0.045),
              scheme.surfaceContainerLow,
            ),
      borderColor: statusColor.withValues(alpha: isDark ? 0.35 : 0.28),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              StatusPill(label: statusLabel, color: statusColor),
              const SizedBox(width: 8),
              if (target != null && target.lanReachable)
                StatusPill(
                  label: 'LAN ${target.lanLatencyMs}ms',
                  color: AirClipTheme.lanGreen,
                  icon: Icons.wifi_rounded,
                  compact: true,
                )
              else if (lastProbe?.vpsReachable == true &&
                  lastProbe!.vpsLatencyMs >= 0)
                StatusPill(
                  label: 'VPS ${lastProbe!.vpsLatencyMs}ms',
                  color: AirClipTheme.relayBlue,
                  icon: Icons.cloud_done_rounded,
                  compact: true,
                ),
              const Spacer(),
              FilledButton.tonalIcon(
                onPressed: probing ? null : onProbe,
                style: FilledButton.styleFrom(
                  padding:
                      const EdgeInsets.symmetric(horizontal: 14, vertical: 8),
                  minimumSize: const Size(0, 36),
                  shape: RoundedRectangleBorder(
                    borderRadius: BorderRadius.circular(14),
                  ),
                ),
                icon: probing
                    ? SizedBox(
                        width: 14,
                        height: 14,
                        child: CircularProgressIndicator(
                          strokeWidth: 2,
                          color: scheme.onSecondaryContainer,
                        ),
                      )
                    : const Icon(Icons.radar_rounded, size: 17),
                label: Text(
                  probing ? '探测中' : '检测连接',
                  style: const TextStyle(fontSize: 13),
                ),
              ),
            ],
          ),
          const SizedBox(height: 16),
          Text(
            headline,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              fontSize: 22,
              fontWeight: FontWeight.w800,
              letterSpacing: -0.3,
              color: scheme.onSurface,
            ),
          ),
          const SizedBox(height: 6),
          Text(
            detail,
            style: TextStyle(
              fontSize: 13,
              height: 1.4,
              color: scheme.onSurfaceVariant,
            ),
          ),
          if (!config.isConfigured) ...[
            const SizedBox(height: 16),
            Row(
              children: [
                Expanded(
                  child: FilledButton.icon(
                    onPressed: onOpenPairing,
                    icon: const Icon(Icons.qr_code_scanner_rounded, size: 18),
                    label: const Text('扫码直连电脑'),
                  ),
                ),
              ],
            ),
          ] else ...[
            const SizedBox(height: 14),
            Wrap(
              spacing: 8,
              runSpacing: 6,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: [
                if (lastRecord != null && lastRecord!.route != 'failed')
                  _buildLastRouteBadge(lastRecord!),
                _MiniMetaChip(
                  icon: config.isPureLanMode
                      ? Icons.wifi_tethering_rounded
                      : Icons.bolt_rounded,
                  text: config.isPureLanMode
                      ? '纯局域网模式（免服务器）'
                      : 'LAN → P2P → 多路中转',
                ),
                if (config.serverUrl.isNotEmpty)
                  _MiniMetaChip(
                    icon: Icons.dns_rounded,
                    text: config.serverUrl
                        .replaceFirst('https://', '')
                        .replaceFirst('http://', ''),
                  ),
                _MiniMetaChip(
                  icon: Icons.timer_outlined,
                  text: 'LAN 探测 ${config.lanProbeTimeoutMs}ms',
                ),
              ],
            ),
          ],
        ],
      ),
    );
  }

  Widget _buildLastRouteBadge(TransferRecord record) {
    final (label, color, icon) = switch (record.route) {
      'lan' => ('最近：局域网直连', AirClipTheme.lanGreen, Icons.wifi_rounded),
      'p2p' => ('最近：P2P 国内直连', AirClipTheme.p2pTeal, Icons.bolt_rounded),
      'stream' => ('最近：公网流式', AirClipTheme.relayBlue, Icons.cloud_done_rounded),
      'offline' => ('最近：离线暂存', AirClipTheme.offlineAmber, Icons.inventory_2_rounded),
      _ => ('最近：已传输', AirClipTheme.relayBlue, Icons.swap_horiz_rounded),
    };
    return StatusPill(
      label: label,
      color: color,
      icon: icon,
      compact: true,
    );
  }

  Widget _buildEmptyDevicesCard(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return FlCard(
      padding: const EdgeInsets.symmetric(horizontal: 20, vertical: 24),
      child: Column(
        children: [
          Container(
            width: 52,
            height: 52,
            decoration: BoxDecoration(
              color: scheme.primaryContainer.withValues(alpha: 0.7),
              borderRadius: BorderRadius.circular(18),
            ),
            child: Icon(
              Icons.qr_code_scanner_rounded,
              color: scheme.onPrimaryContainer,
              size: 26,
            ),
          ),
          const SizedBox(height: 12),
          Text(
            config.isConfigured ? '暂未发现其他在线设备' : '还没有配对任何电脑',
            style: TextStyle(
              fontSize: 15.5,
              fontWeight: FontWeight.w700,
              color: scheme.onSurface,
            ),
          ),
          const SizedBox(height: 4),
          Text(
            config.isConfigured
                ? '请确保电脑端 AirClip 已启动，然后点击上方「检测连接」'
                : '扫描 Windows 端配对二维码，1 秒完成配置与局域网证书绑定',
            textAlign: TextAlign.center,
            style: TextStyle(
              fontSize: 12.5,
              color: scheme.onSurfaceVariant,
            ),
          ),
          const SizedBox(height: 14),
          FilledButton.icon(
            onPressed: config.isConfigured ? onProbe : onOpenPairing,
            icon: Icon(
              config.isConfigured
                  ? Icons.refresh_rounded
                  : Icons.qr_code_scanner_rounded,
              size: 18,
            ),
            label: Text(config.isConfigured ? '立即探测设备' : '立即扫码配对'),
          ),
        ],
      ),
    );
  }

  Widget _buildDeviceGrid(BuildContext context) {
    return GridView.builder(
      shrinkWrap: true,
      physics: const NeverScrollableScrollPhysics(),
      itemCount: devices.length,
      gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(
        crossAxisCount: 2,
        mainAxisSpacing: 10,
        crossAxisSpacing: 10,
        childAspectRatio: 1.24,
      ),
      itemBuilder: (context, index) {
        final dev = devices[index];
        final isDefault = dev.deviceId == config.defaultTargetId ||
            (config.defaultTargetId.isEmpty && devices.length == 1);
        return _DeviceGridCard(
          device: dev,
          isDefault: isDefault,
          onTap: () => onSelectDefaultTarget(dev),
        );
      },
    );
  }
}

class _QuickActionTile extends StatelessWidget {
  const _QuickActionTile({
    required this.icon,
    required this.label,
    required this.sub,
    required this.accent,
    required this.onTap,
  });

  final IconData icon;
  final String label;
  final String sub;
  final Color accent;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    return FlCard(
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 14),
      borderRadius: 20,
      onTap: onTap,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Container(
            width: 38,
            height: 38,
            decoration: BoxDecoration(
              color: accent.withValues(alpha: isDark ? 0.2 : 0.12),
              borderRadius: BorderRadius.circular(12),
            ),
            child: Icon(icon, color: accent, size: 20),
          ),
          const SizedBox(height: 11),
          Text(
            label,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              fontSize: 13.5,
              fontWeight: FontWeight.w700,
              color: scheme.onSurface,
            ),
          ),
          const SizedBox(height: 2),
          Text(
            sub,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              fontSize: 11,
              color: scheme.onSurfaceVariant,
            ),
          ),
        ],
      ),
    );
  }
}

class _DeviceGridCard extends StatelessWidget {
  const _DeviceGridCard({
    required this.device,
    required this.isDefault,
    required this.onTap,
  });

  final DeviceInfo device;
  final bool isDefault;
  final VoidCallback onTap;

  IconData _platformIcon() => switch (device.platform.toLowerCase()) {
        'windows' => Icons.desktop_windows_rounded,
        'macos' => Icons.laptop_mac_rounded,
        'linux' => Icons.terminal_rounded,
        'android' => Icons.phone_android_rounded,
        'ios' => Icons.phone_iphone_rounded,
        _ => Icons.devices_rounded,
      };

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    final statusColor = device.lanReachable
        ? AirClipTheme.lanGreen
        : device.online
            ? AirClipTheme.p2pTeal
            : scheme.outline;

    return FlCard(
      padding: const EdgeInsets.all(14),
      borderRadius: 20,
      color: isDefault
          ? Color.alphaBlend(
              scheme.primary.withValues(alpha: isDark ? 0.14 : 0.07),
              scheme.surfaceContainerLow,
            )
          : scheme.surfaceContainerLow,
      borderColor: isDefault ? scheme.primary : null,
      borderWidth: isDefault ? 1.5 : 1,
      onTap: onTap,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Container(
                width: 34,
                height: 34,
                decoration: BoxDecoration(
                  color: statusColor.withValues(alpha: isDark ? 0.2 : 0.12),
                  borderRadius: BorderRadius.circular(11),
                ),
                child: Icon(_platformIcon(), size: 18, color: statusColor),
              ),
              const Spacer(),
              if (isDefault)
                StatusPill(
                  label: '默认',
                  color: scheme.primary,
                  showDot: false,
                  compact: true,
                )
              else
                Container(
                  width: 9,
                  height: 9,
                  decoration: BoxDecoration(
                    color: statusColor,
                    shape: BoxShape.circle,
                  ),
                ),
            ],
          ),
          const Spacer(),
          Text(
            device.name,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              fontSize: 15,
              fontWeight: FontWeight.w700,
              color: scheme.onSurface,
            ),
          ),
          const SizedBox(height: 5),
          if (device.lanReachable)
            StatusPill(
              label: 'LAN ${device.lanLatencyMs}ms',
              color: AirClipTheme.lanGreen,
              icon: Icons.wifi_rounded,
              compact: true,
            )
          else if (device.online)
            const StatusPill(
              label: 'P2P 国内直连',
              color: AirClipTheme.p2pTeal,
              icon: Icons.bolt_rounded,
              compact: true,
            )
          else
            StatusPill(
              label: '${device.platformLabel} · 离线',
              color: scheme.outline,
              compact: true,
            ),
        ],
      ),
    );
  }
}

class _PulseStatusDot extends StatefulWidget {
  const _PulseStatusDot({required this.active});

  final bool active;

  @override
  State<_PulseStatusDot> createState() => _PulseStatusDotState();
}

class _PulseStatusDotState extends State<_PulseStatusDot>
    with SingleTickerProviderStateMixin {
  late final AnimationController _controller;

  @override
  void initState() {
    super.initState();
    _controller = AnimationController(
      vsync: this,
      duration: const Duration(milliseconds: 1400),
    );
    if (widget.active) {
      _controller.repeat(reverse: true);
    }
  }

  @override
  void didUpdateWidget(covariant _PulseStatusDot oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.active && !_controller.isAnimating) {
      _controller.repeat(reverse: true);
    } else if (!widget.active && _controller.isAnimating) {
      _controller.stop();
      _controller.reset();
    }
  }

  @override
  void dispose() {
    _controller.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    if (!widget.active) {
      return Container(
        width: 10,
        height: 10,
        decoration: BoxDecoration(
          color: scheme.outline.withValues(alpha: 0.45),
          shape: BoxShape.circle,
        ),
      );
    }
    return AnimatedBuilder(
      animation: _controller,
      builder: (context, _) {
        final glow = 0.18 + _controller.value * 0.28;
        return Container(
          width: 18,
          height: 18,
          alignment: Alignment.center,
          decoration: BoxDecoration(
            color: AirClipTheme.lanGreen.withValues(alpha: glow),
            shape: BoxShape.circle,
          ),
          child: Container(
            width: 9,
            height: 9,
            decoration: const BoxDecoration(
              color: AirClipTheme.lanGreen,
              shape: BoxShape.circle,
            ),
          ),
        );
      },
    );
  }
}

class _MiniMetaChip extends StatelessWidget {
  const _MiniMetaChip({
    required this.icon,
    required this.text,
  });

  final IconData icon;
  final String text;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 5),
      decoration: BoxDecoration(
        color: scheme.surfaceContainerHighest.withValues(alpha: 0.55),
        borderRadius: BorderRadius.circular(10),
      ),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(icon, size: 13, color: scheme.onSurfaceVariant),
          const SizedBox(width: 5),
          ConstrainedBox(
            constraints: const BoxConstraints(maxWidth: 190),
            child: Text(
              text,
              maxLines: 1,
              overflow: TextOverflow.ellipsis,
              style: TextStyle(
                fontSize: 11.5,
                color: scheme.onSurfaceVariant,
                fontWeight: FontWeight.w500,
              ),
            ),
          ),
        ],
      ),
    );
  }
}
