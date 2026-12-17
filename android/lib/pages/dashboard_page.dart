import 'package:flutter/material.dart';
import '../widgets/route_panel.dart';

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
    required this.pullingClipboard,
    required this.pushingClipboard,
    required this.onProbe,
    required this.onPullClipboardFromPc,
    required this.onPushClipboardToPc,
    required this.onPinShortcutMenu,
    required this.onSelectDefaultTarget,
    required this.onPickMedia,
    required this.onPickFiles,
    required this.onOpenPairing,
  });

  final AirClipConfig config;
  final List<DeviceInfo> devices;
  final ProbeSummary? lastProbe;
  final bool probing;
  final ReceiverState receiverState;
  final bool pullingClipboard;
  final bool pushingClipboard;
  final VoidCallback onProbe;
  final ValueChanged<String?> onPullClipboardFromPc;
  final ValueChanged<String?> onPushClipboardToPc;
  final VoidCallback onPinShortcutMenu;
  final ValueChanged<DeviceInfo> onSelectDefaultTarget;
  final void Function(String? targetId, String? targetName) onPickMedia;
  final ValueChanged<String?> onPickFiles;
  final VoidCallback onOpenPairing;

  String? get _defaultId {
    final id = config.defaultTargetId;
    return id.trim().isEmpty || id == config.deviceId ? null : id;
  }

  DeviceInfo? get _activeTarget {
    if (devices.isEmpty) return null;
    final defaultId = _defaultId;
    if (defaultId != null) {
      for (final d in devices) {
        if (d.deviceId == defaultId) return d;
      }
      return null;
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
    // Bind each action to this frame, even if a probe finishes during selection.
    final target = _activeTarget;
    final targetId = target?.deviceId ?? _defaultId;
    final targetName = target?.name ??
        (targetId == null ? null : '默认设备（未发现）$targetId');

    return RefreshIndicator(
      onRefresh: () async => onProbe(),
      child: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 116),
        children: [
          // 1. Minimal Branding Header
          Padding(
            padding: const EdgeInsets.fromLTRB(4, 6, 4, 14),
            child: Row(
              children: [
                Container(
                  width: 36,
                  height: 36,
                  decoration: BoxDecoration(
                    color: scheme.primaryContainer,
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Icon(
                    Icons.bolt_rounded,
                    color: scheme.onPrimaryContainer,
                    size: 21,
                  ),
                ),
                const SizedBox(width: 11),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        'AirClip',
                        style: TextStyle(
                          fontSize: 21,
                          fontWeight: FontWeight.w800,
                          letterSpacing: -0.4,
                          color: scheme.onSurface,
                        ),
                      ),
                      Text(
                        config.deviceName,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(
                          fontSize: 12,
                          color: scheme.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
                const SizedBox(width: 8),
                StatusPill(
                  label: receiverState.running ? '前台可接收' : '零后台耗电',
                  color: receiverState.running
                      ? AirClipTheme.lanGreen
                      : scheme.primary,
                  icon: receiverState.running
                      ? Icons.wifi_tethering_rounded
                      : Icons.eco_rounded,
                  compact: true,
                ),
              ],
            ),
          ),

          // 2. Compact Connection, Target Status & Route Control Card
          ValueListenableBuilder(
            valueListenable: RoutePanel.state,
            builder: (context, _, child) =>
                _buildConnectionCard(context, target, targetName),
          ),
          const SizedBox(height: 18),

          // 3. Primary Section: File Transfer (2 big clear cards)
          const SectionHeader(title: '发送文件'),
          Row(
            children: [
              Expanded(
                child: _BigActionCard(
                  icon: Icons.photo_library_rounded,
                  title: '图片 / 视频',
                  subtitle: '支持多选原图流式发送',
                  accent: AirClipTheme.lanGreen,
                  onTap: () => onPickMedia(targetId, targetName),
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: _BigActionCard(
                  icon: Icons.folder_open_rounded,
                  title: '任意文件',
                  subtitle: '大文件零内存占用',
                  accent: AirClipTheme.relayBlue,
                  onTap: () => onPickFiles(targetId),
                ),
              ),
            ],
          ),
          const SizedBox(height: 18),

          // 4. Manual Bidirectional Clipboard Sync (Text + PC Screenshot)
          SectionHeader(
            title: '手动剪贴板（文本 / 截图）',
            trailing: TextButton.icon(
              onPressed: onPinShortcutMenu,
              style: TextButton.styleFrom(
                padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 2),
                minimumSize: Size.zero,
                tapTargetSize: MaterialTapTargetSize.shrinkWrap,
              ),
              icon: const Icon(Icons.add_to_home_screen_rounded, size: 15),
              label: const Text('桌面快捷方式', style: TextStyle(fontSize: 12)),
            ),
          ),
          Row(
            children: [
              Expanded(
                child: _BigActionCard(
                  icon: Icons.download_rounded,
                  title: pullingClipboard ? '拉取中...' : '取电脑剪贴板',
                  subtitle: '电脑 → 手机最新一条',
                  accent: scheme.primary,
                  loading: pullingClipboard,
                  onTap: pullingClipboard
                      ? null
                      : () => onPullClipboardFromPc(targetId),
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: _BigActionCard(
                  icon: Icons.upload_rounded,
                  title: pushingClipboard ? '发送中...' : '发手机剪贴板',
                  subtitle: '手机 → 电脑最新一条',
                  accent: AirClipTheme.clipboardPurple,
                  loading: pushingClipboard,
                  onTap: pushingClipboard
                      ? null
                      : () => onPushClipboardToPc(targetId),
                ),
              ),
            ],
          ),
        ],
      ),
    );
  }

  Widget _buildConnectionCard(
    BuildContext context,
    DeviceInfo? target,
    String? targetName,
  ) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    final Color statusColor;
    final String statusLabel;
    final String latencyText;
    final String headline;
    final String detail;
    final bool showingLanLatency;
    final mask = RoutePanel.mask(config, target?.deviceId);
    final offline = RoutePanel.state.value['disconnect'] == true;
    if (!config.isConfigured) {
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = '未配对';
      latencyText = '';
      headline = '扫码直连电脑';
      detail = '在电脑端托盘右键「显示配对二维码」，扫码即可完成配置';
      showingLanLatency = false;
    } else if (target == null && targetName != null) {
      showingLanLatency = false;
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = '待探测';
      latencyText = '';
      headline = targetName;
      detail = '仍以默认设备为目标。请重新探测或手动切换设备。';
    } else if ((offline || !config.hasServerUrl) && mask & 1 == 0) {
      showingLanLatency = false;
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = offline ? '已断开服务器' : '未配置服务器';
      latencyText = '';
      headline = target?.name ?? '等待设备';
      detail = '当前通道需要服务器。请启用局域网直连或连接服务器。';
    } else if (mask & 1 != 0 && target != null && target.lanReachable) {
      showingLanLatency = true;
      statusColor = AirClipTheme.lanGreen;
      statusLabel = '局域网直连';
      latencyText = target.lanLatencyMs >= 0 ? '${target.lanLatencyMs}ms' : '';
      headline = target.name;
      detail = receiverState.lanAddr.isNotEmpty
          ? '本机前台监听已就绪 (${receiverState.lanAddr}) · 打开首页即可互传'
          : '局域网加密直连已就绪 · 退出 App 自动零耗电';
    } else if (!offline &&
        mask & 6 != 0 &&
        (lastProbe?.vpsReachable == true ||
            (target != null && target.online))) {
      showingLanLatency = false;
      statusColor = AirClipTheme.p2pTeal;
      statusLabel = '公网就绪';
      latencyText = (lastProbe != null && lastProbe!.vpsLatencyMs >= 0)
          ? '${lastProbe!.vpsLatencyMs}ms'
          : '';
      headline = target?.name ?? '公网通道已连接';
      detail = '打开首页自动接收电脑发来的文件，退出后零后台驻留';
    } else if (offline || mask == 1) {
      showingLanLatency = false;
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = '仅局域网';
      latencyText = '';
      headline = target?.name ?? '等待直连';
      detail = '请让手机与电脑接入同一局域网后点击「探测」';
    } else {
      showingLanLatency = false;
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = '待探测';
      latencyText = '';
      headline = target?.name ?? '点击右侧探测连接';
      detail = lastProbe?.vpsError ?? '点击「探测」刷新局域网与公网连接状态';
    }

    return FlCard(
      padding: const EdgeInsets.all(18),
      borderRadius: 22,
      animate: true,
      color: isDark
          ? scheme.surfaceContainer
          : Color.alphaBlend(
              scheme.primary.withValues(alpha: 0.04),
              scheme.surfaceContainerLow,
            ),
      borderColor: statusColor.withValues(alpha: isDark ? 0.35 : 0.28),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          // Top row: flexible status pills on left + fixed right-aligned Probe button
          Row(
            crossAxisAlignment: CrossAxisAlignment.center,
            children: [
              Expanded(
                child: Wrap(
                  spacing: 6,
                  runSpacing: 6,
                  crossAxisAlignment: WrapCrossAlignment.center,
                  children: [
                    StatusPill(
                      label: statusLabel,
                      color: statusColor,
                      compact: true,
                    ),
                    if (latencyText.isNotEmpty)
                      StatusPill(
                        label: latencyText,
                        color: showingLanLatency
                            ? AirClipTheme.lanGreen
                            : AirClipTheme.relayBlue,
                        showDot: false,
                        compact: true,
                      ),
                  ],
                ),
              ),
              const SizedBox(width: 8),
              FilledButton.tonalIcon(
                onPressed: probing ? null : onProbe,
                style: FilledButton.styleFrom(
                  padding: const EdgeInsets.symmetric(
                    horizontal: 12,
                    vertical: 6,
                  ),
                  minimumSize: const Size(0, 34),
                  tapTargetSize: MaterialTapTargetSize.shrinkWrap,
                  shape: RoundedRectangleBorder(
                    borderRadius: BorderRadius.circular(12),
                  ),
                ),
                icon: probing
                    ? SizedBox(
                        width: 13,
                        height: 13,
                        child: CircularProgressIndicator(
                          strokeWidth: 2,
                          color: scheme.onSecondaryContainer,
                        ),
                      )
                    : const Icon(Icons.radar_rounded, size: 16),
                label: Text(
                  probing ? '探测中' : '探测',
                  style: const TextStyle(fontSize: 12.5),
                ),
              ),
            ],
          ),
          const SizedBox(height: 14),
          Text(
            headline,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              fontSize: 20,
              fontWeight: FontWeight.w800,
              letterSpacing: -0.3,
              color: scheme.onSurface,
            ),
          ),
          const SizedBox(height: 5),
          Text(
            detail,
            style: TextStyle(
              fontSize: 12.5,
              height: 1.4,
              color: scheme.onSurfaceVariant,
            ),
          ),
          if (!config.isConfigured) ...[
            const SizedBox(height: 14),
            SizedBox(
              width: double.infinity,
              child: FilledButton.icon(
                onPressed: onOpenPairing,
                icon: const Icon(Icons.qr_code_scanner_rounded, size: 18),
                label: const Text('扫码配对电脑'),
              ),
            ),
          ] else ...[
            if (devices.length > 1 || (target == null && devices.isNotEmpty)) ...[
              const SizedBox(height: 12),
              Wrap(
                spacing: 8,
                runSpacing: 6,
                children: devices.map((dev) {
                  final isSelected = dev.deviceId == target?.deviceId;
                  return ChoiceChip(
                    label: Text(dev.name, style: const TextStyle(fontSize: 12)),
                    avatar: Icon(
                      switch (dev) {
                        DeviceInfo(lanReachable: true) => Icons.lan_rounded,
                        DeviceInfo(online: true) => Icons.cloud_done_rounded,
                        _ => Icons.desktop_windows_rounded,
                      },
                      size: 15,
                    ),
                    selected: isSelected,
                    onSelected: (_) => onSelectDefaultTarget(dev),
                    visualDensity: VisualDensity.compact,
                  );
                }).toList(),
              ),
            ],
            const Divider(height: 24),
            RoutePanel(config: config, peer: target),
          ],
        ],
      ),
    );
  }
}

class _BigActionCard extends StatelessWidget {
  const _BigActionCard({
    required this.icon,
    required this.title,
    required this.subtitle,
    required this.accent,
    required this.onTap,
    this.loading = false,
  });

  final IconData icon;
  final String title;
  final String subtitle;
  final Color accent;
  final VoidCallback? onTap;
  final bool loading;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    return FlCard(
      padding: const EdgeInsets.all(15),
      borderRadius: 20,
      onTap: onTap,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Container(
            width: 40,
            height: 40,
            decoration: BoxDecoration(
              color: accent.withValues(alpha: isDark ? 0.22 : 0.12),
              borderRadius: BorderRadius.circular(13),
            ),
            child: loading
                ? Padding(
                    padding: const EdgeInsets.all(10),
                    child: CircularProgressIndicator(
                      strokeWidth: 2.2,
                      color: accent,
                    ),
                  )
                : Icon(icon, color: accent, size: 21),
          ),
          const SizedBox(height: 12),
          Text(
            title,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(
              fontSize: 15,
              fontWeight: FontWeight.w700,
              color: scheme.onSurface,
            ),
          ),
          const SizedBox(height: 3),
          Text(
            subtitle,
            maxLines: 1,
            overflow: TextOverflow.ellipsis,
            style: TextStyle(fontSize: 11.5, color: scheme.onSurfaceVariant),
          ),
        ],
      ),
    );
  }
}
