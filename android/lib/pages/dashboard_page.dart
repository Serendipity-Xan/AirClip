import 'package:flutter/material.dart';
import '../widgets/route_panel.dart';
import '../widgets/target_picker.dart';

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
    required this.onPullClipboard,
    this.onChoosePullSource,
    required this.onPushClipboardToPc,
    required this.onPinShortcutMenu,
    required this.onPickMedia,
    required this.onPickFiles,
    required this.onOpenPairing,
    this.onConfigureServer,
    this.lanOutbox,
    this.selectedCount = 0,
    this.onContinue,
    this.onDiscard,
  });

  final AirClipConfig config;
  final List<DeviceInfo> devices;
  final ProbeSummary? lastProbe;
  final bool probing;
  final ReceiverState receiverState;
  final bool pullingClipboard;
  final bool pushingClipboard;
  final VoidCallback onProbe;
  final VoidCallback onPullClipboard;
  final VoidCallback? onChoosePullSource;
  final VoidCallback onPushClipboardToPc;
  final VoidCallback onPinShortcutMenu;
  final VoidCallback onPickMedia;
  final VoidCallback onPickFiles;
  final VoidCallback onOpenPairing;
  final VoidCallback? onConfigureServer;
  final Widget? lanOutbox;
  final int selectedCount;
  final VoidCallback? onContinue;
  final VoidCallback? onDiscard;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final target = devices.length == 1 ? devices.single : null;
    final source = automaticPullSource(devices);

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
                  label: receiverState.running ? '前台可接收' : '接收未启动',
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
                _buildConnectionCard(context, target),
          ),
          const SizedBox(height: 18),

          if (lanOutbox != null) lanOutbox!,

          // 3. Primary Section: File Transfer (2 big clear cards)
          const SectionHeader(title: '发送文件'),
          if (selectedCount > 0)
            Row(
              children: [
                Expanded(child: Text('已选 $selectedCount 项')),
                if (devices.isEmpty || !config.isConfigured)
                  TextButton(onPressed: onOpenPairing, child: const Text('添加设备'))
                else
                  TextButton(onPressed: onContinue, child: const Text('继续发送')),
                IconButton(
                  onPressed: onDiscard,
                  tooltip: '清除选择',
                  icon: const Icon(Icons.close_rounded),
                ),
              ],
            ),
          Row(
            children: [
              Expanded(
                child: _BigActionCard(
                  icon: Icons.photo_library_rounded,
                  title: '图片 / 视频',
                  subtitle: '支持多选原图流式发送',
                  accent: AirClipTheme.lanGreen,
                  onTap: onPickMedia,
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: _BigActionCard(
                  icon: Icons.folder_open_rounded,
                  title: '任意文件',
                  subtitle: '大文件零内存占用',
                  accent: AirClipTheme.relayBlue,
                  onTap: onPickFiles,
                ),
              ),
            ],
          ),
          const SizedBox(height: 18),

          // 4. Manual clipboard actions
          SectionHeader(
            title: '手动剪贴板',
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
                  title: pullingClipboard ? '正在拉取剪贴板…' : '拉取剪贴板',
                  subtitle: source == null
                      ? (devices.isEmpty ? '从其他设备拉取' : '点此选择来源')
                      : '${source.defaultPullSource ? '默认' : '来源'} · ${source.name}',
                  chooseSource: onChoosePullSource,
                  accent: scheme.primary,
                  loading: pullingClipboard,
                  onTap: pullingClipboard ? null : onPullClipboard,
                ),
              ),
              const SizedBox(width: 10),
              Expanded(
                child: _BigActionCard(
                  icon: Icons.upload_rounded,
                  title: pushingClipboard ? '发送中...' : '发手机剪贴板',
                  subtitle: '发送本机当前内容',
                  accent: AirClipTheme.clipboardPurple,
                  loading: pushingClipboard,
                  onTap: pushingClipboard ? null : onPushClipboardToPc,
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
    final offline = config.hasServerUrl && RoutePanel.state.value['disconnect'] == true;
    final sample = lastProbe;
    final serverReady = sample?.vpsReachable == true || receiverState.wsConnected;
    final measured = !probing && target != null && sample != null &&
        sample.devices.any((d) => d.samePullIdentity(target));
    if (!config.isConfigured) {
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = '未配对';
      latencyText = '';
      headline = '扫码直连电脑';
      detail = '在电脑端托盘右键「显示配对二维码」，扫码即可完成配置';
      showingLanLatency = false;
    } else if (devices.length > 1) {
      showingLanLatency = false;
      statusColor = scheme.primary;
      statusLabel = '${devices.length} 台设备';
      latencyText = '';
      headline = '发送时选择设备';
      detail = '发送时每次选设备，置顶只影响排序。拉取可单独设置默认来源。';
    } else if (target == null || config.needsTargetSelection) {
      showingLanLatency = false;
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = target == null ? '待探测' : '待确认';
      latencyText = '';
      headline = target?.name ?? '暂无设备';
      detail = target == null ? '请扫码配对，或在「设置 → 本机与设备 → 设备管理」添加或恢复设备。' : '原置顶设备已移除，下次发送时请确认设备。';
    } else if (RoutePanel.pending(target.deviceId) || mask == 0) {
      showingLanLatency = false;
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = RoutePanel.pending(target.deviceId)
          ? '通道待确认'
          : offline ? '已断开服务器' : RoutePanel.restriction(config) ?? '无可用通道';
      latencyText = '';
      headline = target.name;
      detail = '请在「传输通道」中检查通道偏好与服务器设置。';
    } else if (mask & 1 != 0 && target.lanReachable) {
      showingLanLatency = true;
      statusColor = AirClipTheme.lanGreen;
      statusLabel = '局域网直连';
      latencyText = measured && target.lanLatencyMs >= 0 &&
              sample.devices.any((d) => d.deviceId == target.deviceId && d.lanReachable &&
                  d.bestLanAddr == target.bestLanAddr && d.lanLatencyMs == target.lanLatencyMs)
          ? '${target.lanLatencyMs}ms' : '';
      headline = target.name;
      detail = receiverState.lanAddr.isNotEmpty
          ? '本机前台监听已就绪 (${receiverState.lanAddr}) · 打开首页即可互传'
          : '局域网加密直连已就绪';
    } else if (offline || !config.hasServerUrl || mask & 6 == 0) {
      showingLanLatency = false;
      statusColor = AirClipTheme.offlineAmber;
      statusLabel = offline ? '已断开服务器' : '仅局域网';
      latencyText = '';
      headline = target.name;
      detail = '请让两台设备接入同一局域网后点击「探测」';
    } else {
      showingLanLatency = false;
      headline = target.name;
      // Registration measures the server even when the selected device is offline.
      latencyText = measured && sample.vpsReachable && sample.vpsLatencyMs >= 0
          ? '${sample.vpsLatencyMs}ms' : '';
      final presence = serverReady ? target.publicOnline : null;
      final conflict = RoutePanel.row(target.deviceId)['conflict'] != null;
      statusColor = presence == true ? AirClipTheme.p2pTeal : AirClipTheme.offlineAmber;
      statusLabel = switch (presence) {
        true => '公网在线',
        false => '设备离线',
        null when !serverReady && sample?.vpsError == '服务器不可达' => '服务器不可达',
        null => '状态未知',
      };
      if (conflict) {
        detail = '请先解决传输通道设置冲突';
      } else if (presence == false && mask & 4 != 0) {
        detail = '服务器可达，可公网暂存';
      } else if (presence == false) {
        detail = '服务器可达，设备上线后可发送';
      } else if (presence == true) {
        detail = mask == 4 ? '仅公网中转' : '服务器可达，设备在线';
      } else if (serverReady) {
        detail = '服务器可达，尚未确认设备状态';
      } else {
        detail = sample?.vpsError == '服务器不可达'
            ? '无法确认设备状态，请检查网络后重新探测'
            : sample?.vpsError ?? '点击「探测」刷新局域网与公网连接状态';
      }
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
                      Tooltip(
                        message: showingLanLatency
                            ? '本机到目标设备的局域网探测耗时'
                            : '本机向服务器注册并获取设备名单的耗时',
                        child: StatusPill(
                          label: latencyText,
                          color: showingLanLatency
                              ? AirClipTheme.lanGreen
                              : AirClipTheme.relayBlue,
                          showDot: false,
                          compact: true,
                        ),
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
            if (devices.length <= 1) ...[
              const Divider(height: 24),
              RoutePanel(config: config, peer: target, onConfigureServer: onConfigureServer),
            ] else
              ExpansionTile(
                tilePadding: EdgeInsets.zero,
                title: const Text('各设备传输通道'),
                children: [
                  for (final peer in devices)
                    ListTile(
                      title: Text('${peer.name} · ${peer.deviceId}'),
                      subtitle: Text(RoutePanel.description(config, peer.deviceId)),
                      onTap: () => RoutePanel.edit(context, peer.deviceId, peer.name, config,
                          onConfigureServer: onConfigureServer),
                    ),
                ],
              ),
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
    this.chooseSource,
  });

  final IconData icon;
  final String title;
  final String subtitle;
  final Color accent;
  final VoidCallback? onTap;
  final bool loading;
  final VoidCallback? chooseSource;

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
          Row(children: [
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
            if (chooseSource != null) ...[
              const Spacer(),
              IconButton(
                tooltip: '临时选择拉取来源',
                onPressed: loading ? null : chooseSource,
                constraints: const BoxConstraints.tightFor(width: 40, height: 40),
                icon: const Icon(Icons.keyboard_arrow_down_rounded),
              ),
            ],
          ]),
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
