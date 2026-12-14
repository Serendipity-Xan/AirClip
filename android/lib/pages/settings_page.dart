import 'package:flutter/material.dart';

import '../models/airclip_models.dart';
import '../theme/airclip_theme.dart';
import '../widgets/fl_card.dart';

class SettingsPage extends StatefulWidget {
  const SettingsPage({
    super.key,
    required this.config,
    required this.receiverRunning,
    required this.hasNotificationPermission,
    required this.ignoringBatteryOptimizations,
    required this.onSaveServerSettings,
    required this.onScanQr,
    required this.onPastePairingUri,
    required this.onChangeThemeMode,
    required this.onChangeSeedColor,
    required this.onSetBundledLiveSync,
    required this.onToggleAutoSyncClipboardOnResume,
    required this.onChangeReceiverAutoSleepMinutes,
    required this.onToggleExcludeFromRecents,
    required this.onChangeLanTimeout,
    required this.onChangeRelayMaxThreads,
    required this.onRequestNotificationPermission,
    required this.onOpenBatteryOptimizationSettings,
  });

  final AirClipConfig config;
  final bool receiverRunning;
  final bool hasNotificationPermission;
  final bool ignoringBatteryOptimizations;
  final Future<void> Function({
    required String serverUrl,
    required String token,
    required String deviceName,
    required String manualLanAddr,
  }) onSaveServerSettings;
  final VoidCallback onScanQr;
  final VoidCallback onPastePairingUri;
  final ValueChanged<ThemeMode> onChangeThemeMode;
  final ValueChanged<Color> onChangeSeedColor;
  final ValueChanged<bool> onSetBundledLiveSync;
  final ValueChanged<bool> onToggleAutoSyncClipboardOnResume;
  final ValueChanged<int> onChangeReceiverAutoSleepMinutes;
  final ValueChanged<bool> onToggleExcludeFromRecents;
  final ValueChanged<int> onChangeLanTimeout;
  final ValueChanged<int> onChangeRelayMaxThreads;
  final VoidCallback onRequestNotificationPermission;
  final VoidCallback onOpenBatteryOptimizationSettings;

  @override
  State<SettingsPage> createState() => _SettingsPageState();
}

class _SettingsPageState extends State<SettingsPage> {
  late final TextEditingController _serverCtrl;
  late final TextEditingController _tokenCtrl;
  late final TextEditingController _nameCtrl;
  late final TextEditingController _lanCtrl;
  bool _obscureToken = true;
  bool _saving = false;
  late double _lanTimeoutSlider;
  late double _relayThreadsSlider;

  @override
  void initState() {
    super.initState();
    _serverCtrl = TextEditingController(text: widget.config.serverUrl);
    _tokenCtrl = TextEditingController(text: widget.config.token);
    _nameCtrl = TextEditingController(text: widget.config.deviceName);
    _lanCtrl = TextEditingController(text: widget.config.manualLanAddr);
    _lanTimeoutSlider = widget.config.lanProbeTimeoutMs.toDouble().clamp(150, 1000);
    _relayThreadsSlider = widget.config.relayMaxThreads.toDouble().clamp(1, 12);
  }

  @override
  void didUpdateWidget(covariant SettingsPage oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.config.serverUrl != widget.config.serverUrl &&
        _serverCtrl.text != widget.config.serverUrl) {
      _serverCtrl.text = widget.config.serverUrl;
    }
    if (oldWidget.config.token != widget.config.token &&
        _tokenCtrl.text != widget.config.token) {
      _tokenCtrl.text = widget.config.token;
    }
    if (oldWidget.config.deviceName != widget.config.deviceName &&
        _nameCtrl.text != widget.config.deviceName) {
      _nameCtrl.text = widget.config.deviceName;
    }
    if (oldWidget.config.manualLanAddr != widget.config.manualLanAddr &&
        _lanCtrl.text != widget.config.manualLanAddr) {
      _lanCtrl.text = widget.config.manualLanAddr;
    }
    if (oldWidget.config.lanProbeTimeoutMs != widget.config.lanProbeTimeoutMs) {
      _lanTimeoutSlider =
          widget.config.lanProbeTimeoutMs.toDouble().clamp(150, 1000);
    }
    if (oldWidget.config.relayMaxThreads != widget.config.relayMaxThreads) {
      _relayThreadsSlider =
          widget.config.relayMaxThreads.toDouble().clamp(1, 12);
    }
  }

  @override
  void dispose() {
    _serverCtrl.dispose();
    _tokenCtrl.dispose();
    _nameCtrl.dispose();
    _lanCtrl.dispose();
    super.dispose();
  }

  Future<void> _handleSave() async {
    setState(() => _saving = true);
    try {
      await widget.onSaveServerSettings(
        serverUrl: _serverCtrl.text.trim(),
        token: _tokenCtrl.text.trim(),
        deviceName: _nameCtrl.text.trim(),
        manualLanAddr: _lanCtrl.text.trim(),
      );
    } finally {
      if (mounted) setState(() => _saving = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    return Scaffold(
      backgroundColor: Colors.transparent,
      appBar: AppBar(title: const Text('设置')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 4, 16, 32),
        children: [
          // 1. Server & Pairing
          const SectionHeader(title: '服务器与配对'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Expanded(
                      child: FilledButton.icon(
                        onPressed: widget.onScanQr,
                        icon: const Icon(Icons.qr_code_scanner_rounded, size: 19),
                        label: const Text('扫码配对'),
                      ),
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: OutlinedButton.icon(
                        onPressed: widget.onPastePairingUri,
                        icon: const Icon(Icons.link_rounded, size: 19),
                        label: const Text('粘贴配对链接'),
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 16),
                TextField(
                  controller: _serverCtrl,
                  keyboardType: TextInputType.url,
                  decoration: const InputDecoration(
                    labelText: '服务器地址（可选，留空为纯局域网直连）',
                    hintText: 'https://clip.example.com/airclip',
                    prefixIcon: Icon(Icons.cloud_outlined),
                  ),
                ),
                const SizedBox(height: 12),
                TextField(
                  controller: _tokenCtrl,
                  obscureText: _obscureToken,
                  decoration: InputDecoration(
                    labelText: '共享密钥 (Token · 扫码自动填入)',
                    hintText: '32 位以上共享密钥',
                    prefixIcon: const Icon(Icons.key_rounded),
                    suffixIcon: IconButton(
                      tooltip: _obscureToken ? '显示密钥' : '隐藏密钥',
                      onPressed: () =>
                          setState(() => _obscureToken = !_obscureToken),
                      icon: Icon(
                        _obscureToken
                            ? Icons.visibility_outlined
                            : Icons.visibility_off_outlined,
                      ),
                    ),
                  ),
                ),
                const SizedBox(height: 12),
                TextField(
                  controller: _nameCtrl,
                  decoration: InputDecoration(
                    labelText: '本机设备名称',
                    hintText: '例如 Xiaomi 14',
                    prefixIcon: const Icon(Icons.smartphone_rounded),
                    helperText: widget.config.deviceId.isNotEmpty
                        ? '设备 ID: ${widget.config.deviceId}'
                        : null,
                  ),
                ),
                const SizedBox(height: 12),
                TextField(
                  controller: _lanCtrl,
                  decoration: const InputDecoration(
                    labelText: '手动局域网地址兜底（可选）',
                    hintText: '192.168.1.105:18443',
                    prefixIcon: Icon(Icons.lan_outlined),
                  ),
                ),
                const SizedBox(height: 16),
                SizedBox(
                  width: double.infinity,
                  child: FilledButton.tonalIcon(
                    onPressed: _saving ? null : _handleSave,
                    icon: _saving
                        ? const SizedBox(
                            width: 16,
                            height: 16,
                            child: CircularProgressIndicator(strokeWidth: 2),
                          )
                        : const Icon(Icons.save_rounded, size: 19),
                    label: Text(_saving ? '保存并探测中...' : '保存配置并测试连接'),
                  ),
                ),
              ],
            ),
          ),

          const SizedBox(height: 22),

          // 2. Appearance (FlClash Style)
          const SectionHeader(title: '外观风格'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  '主题模式',
                  style: TextStyle(
                    fontSize: 14,
                    fontWeight: FontWeight.w600,
                    color: scheme.onSurface,
                  ),
                ),
                const SizedBox(height: 10),
                SizedBox(
                  width: double.infinity,
                  child: SegmentedButton<ThemeMode>(
                    showSelectedIcon: false,
                    segments: const [
                      ButtonSegment<ThemeMode>(
                        value: ThemeMode.system,
                        label: Text('跟随系统'),
                        icon: Icon(Icons.brightness_auto_rounded, size: 17),
                      ),
                      ButtonSegment<ThemeMode>(
                        value: ThemeMode.light,
                        label: Text('浅色'),
                        icon: Icon(Icons.light_mode_rounded, size: 17),
                      ),
                      ButtonSegment<ThemeMode>(
                        value: ThemeMode.dark,
                        label: Text('深色'),
                        icon: Icon(Icons.dark_mode_rounded, size: 17),
                      ),
                    ],
                    selected: {widget.config.themeMode},
                    onSelectionChanged: (set) {
                      if (set.isNotEmpty) widget.onChangeThemeMode(set.first);
                    },
                  ),
                ),
                const SizedBox(height: 18),
                Text(
                  '主题强调色',
                  style: TextStyle(
                    fontSize: 14,
                    fontWeight: FontWeight.w600,
                    color: scheme.onSurface,
                  ),
                ),
                const SizedBox(height: 12),
                Row(
                  mainAxisAlignment: MainAxisAlignment.spaceBetween,
                  children: AirClipTheme.accentPresets.map((preset) {
                    final selected =
                        preset.color.toARGB32() == widget.config.seedColorValue;
                    return Tooltip(
                      message: preset.name,
                      child: GestureDetector(
                        onTap: () => widget.onChangeSeedColor(preset.color),
                        child: Column(
                          mainAxisSize: MainAxisSize.min,
                          children: [
                            AnimatedContainer(
                              duration: const Duration(milliseconds: 220),
                              width: 42,
                              height: 42,
                              padding: const EdgeInsets.all(3),
                              decoration: BoxDecoration(
                                shape: BoxShape.circle,
                                border: Border.all(
                                  color: selected
                                      ? preset.color
                                      : Colors.transparent,
                                  width: 2.2,
                                ),
                              ),
                              child: Container(
                                decoration: BoxDecoration(
                                  color: preset.color,
                                  shape: BoxShape.circle,
                                ),
                                child: AnimatedScale(
                                  scale: selected ? 1 : 0,
                                  duration: const Duration(milliseconds: 180),
                                  child: const Icon(
                                    Icons.check_rounded,
                                    color: Colors.white,
                                    size: 18,
                                  ),
                                ),
                              ),
                            ),
                            const SizedBox(height: 5),
                            Text(
                              preset.name,
                              style: TextStyle(
                                fontSize: 10.5,
                                fontWeight: selected
                                    ? FontWeight.w700
                                    : FontWeight.w500,
                                color: selected
                                    ? scheme.primary
                                    : scheme.onSurfaceVariant,
                              ),
                            ),
                          ],
                        ),
                      ),
                    );
                  }).toList(),
                ),
              ],
            ),
          ),

          const SizedBox(height: 22),

          // 3. Opt-in Live Receiver & Incremental Clipboard Sync
          const SectionHeader(title: '实时接收与剪贴板同步（可选）'),
          FlCard(
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 14),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Container(
                      width: 38,
                      height: 38,
                      decoration: BoxDecoration(
                        color: ((widget.config.clipboardSyncEnabled ||
                                    widget.receiverRunning)
                                ? AirClipTheme.lanGreen
                                : AirClipTheme.clipboardPurple)
                            .withValues(alpha: isDark ? 0.22 : 0.12),
                        borderRadius: BorderRadius.circular(12),
                      ),
                      child: Icon(
                        (widget.config.clipboardSyncEnabled ||
                                widget.receiverRunning)
                            ? Icons.sensors_rounded
                            : Icons.sync_disabled_rounded,
                        size: 20,
                        color: (widget.config.clipboardSyncEnabled ||
                                widget.receiverRunning)
                            ? AirClipTheme.lanGreen
                            : AirClipTheme.clipboardPurple,
                      ),
                    ),
                    const SizedBox(width: 12),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            '开启实时接收与剪贴板同步',
                            style: TextStyle(
                              fontSize: 14.5,
                              fontWeight: FontWeight.w600,
                              color: scheme.onSurface,
                            ),
                          ),
                          const SizedBox(height: 2),
                          Text(
                            '默认关闭以保持零耗电；开启后常驻后台实时接收并增量同步剪贴板（会明显增加耗电）',
                            style: TextStyle(
                              fontSize: 12,
                              color: scheme.onSurfaceVariant,
                            ),
                          ),
                        ],
                      ),
                    ),
                    Switch(
                      value: widget.config.clipboardSyncEnabled ||
                          widget.receiverRunning,
                      onChanged: widget.onSetBundledLiveSync,
                    ),
                  ],
                ),
                if (widget.config.clipboardSyncEnabled ||
                    widget.receiverRunning) ...[
                  Divider(
                    height: 26,
                    color: scheme.outlineVariant.withValues(alpha: 0.45),
                  ),
                  Row(
                    children: [
                      Container(
                        width: 38,
                        height: 38,
                        decoration: BoxDecoration(
                          color: AirClipTheme.clipboardPurple
                              .withValues(alpha: isDark ? 0.22 : 0.12),
                          borderRadius: BorderRadius.circular(12),
                        ),
                        child: const Icon(
                          Icons.sync_rounded,
                          size: 20,
                          color: AirClipTheme.clipboardPurple,
                        ),
                      ),
                      const SizedBox(width: 12),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              '回到前台时自动增量同步剪贴板',
                              style: TextStyle(
                                fontSize: 14.5,
                                fontWeight: FontWeight.w600,
                                color: scheme.onSurface,
                              ),
                            ),
                            const SizedBox(height: 2),
                            Text(
                              '仅当内容发生新增变化时才推送，不重复同步历史剪贴板',
                              style: TextStyle(
                                fontSize: 12,
                                color: scheme.onSurfaceVariant,
                              ),
                            ),
                          ],
                        ),
                      ),
                      Switch(
                        value: widget.config.autoSyncClipboardOnResume,
                        onChanged: widget.onToggleAutoSyncClipboardOnResume,
                      ),
                    ],
                  ),
                  Divider(
                    height: 26,
                    color: scheme.outlineVariant.withValues(alpha: 0.45),
                  ),
                  Text(
                    '实时接收自动休眠',
                    style: TextStyle(
                      fontSize: 14.5,
                      fontWeight: FontWeight.w600,
                      color: scheme.onSurface,
                    ),
                  ),
                  const SizedBox(height: 4),
                  Text(
                    '默认常驻后台不自动断开；也可按需设置无传输自动休眠以进一步省电',
                    style: TextStyle(
                      fontSize: 12,
                      color: scheme.onSurfaceVariant,
                    ),
                  ),
                  const SizedBox(height: 12),
                  SizedBox(
                    width: double.infinity,
                    child: SegmentedButton<int>(
                      showSelectedIcon: false,
                      segments: const [
                        ButtonSegment<int>(
                          value: 0,
                          label: Text('常驻后台'),
                        ),
                        ButtonSegment<int>(
                          value: 15,
                          label: Text('15 分钟'),
                        ),
                        ButtonSegment<int>(
                          value: 30,
                          label: Text('30 分钟'),
                        ),
                      ],
                      selected: {widget.config.receiverAutoSleepMinutes},
                      onSelectionChanged: (set) {
                        if (set.isNotEmpty) {
                          widget.onChangeReceiverAutoSleepMinutes(set.first);
                        }
                      },
                    ),
                  ),
                  Divider(
                    height: 26,
                    color: scheme.outlineVariant.withValues(alpha: 0.45),
                  ),
                  Row(
                    children: [
                      Icon(
                        widget.ignoringBatteryOptimizations
                            ? Icons.verified_user_rounded
                            : Icons.battery_saver_rounded,
                        color: widget.ignoringBatteryOptimizations
                            ? AirClipTheme.lanGreen
                            : AirClipTheme.offlineAmber,
                        size: 20,
                      ),
                      const SizedBox(width: 10),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              widget.ignoringBatteryOptimizations
                                  ? '后台防杀：已忽略电池优化'
                                  : '后台防杀：建议设为「无限制」',
                              style: TextStyle(
                                fontSize: 13.5,
                                fontWeight: FontWeight.w600,
                                color: scheme.onSurface,
                              ),
                            ),
                            const SizedBox(height: 2),
                            Text(
                              widget.ignoringBatteryOptimizations
                                  ? '系统不会轻易在后台终止实时接收服务'
                                  : '若熄屏后后台收不到同步，请在电池优化中将 AirClip 设为无限制',
                              style: TextStyle(
                                fontSize: 12,
                                color: scheme.onSurfaceVariant,
                              ),
                            ),
                          ],
                        ),
                      ),
                      TextButton(
                        onPressed: widget.onOpenBatteryOptimizationSettings,
                        child: Text(
                          widget.ignoringBatteryOptimizations ? '查看' : '去设置',
                        ),
                      ),
                    ],
                  ),
                ],
                Divider(
                  height: 26,
                  color: scheme.outlineVariant.withValues(alpha: 0.45),
                ),
                Container(
                  width: double.infinity,
                  padding: const EdgeInsets.all(12),
                  decoration: BoxDecoration(
                    color: scheme.surfaceContainerHighest
                        .withValues(alpha: isDark ? 0.4 : 0.55),
                    borderRadius: BorderRadius.circular(14),
                  ),
                  child: Row(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Icon(
                        Icons.dashboard_customize_rounded,
                        size: 19,
                        color: scheme.primary,
                      ),
                      const SizedBox(width: 10),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              '快捷磁贴：在任意应用一键增量同步',
                              style: TextStyle(
                                fontSize: 13,
                                fontWeight: FontWeight.w700,
                                color: scheme.onSurface,
                              ),
                            ),
                            const SizedBox(height: 3),
                            Text(
                              '开启同步后，可将系统控制中心的「AirClip 剪贴板」磁贴拖入面板，在任意应用下拉一键推送新剪贴板（受 Android 10+ 限制，后台无法静默读取本机剪贴板）。',
                              style: TextStyle(
                                fontSize: 12,
                                height: 1.4,
                                color: scheme.onSurfaceVariant,
                              ),
                            ),
                          ],
                        ),
                      ),
                    ],
                  ),
                ),
              ],
            ),
          ),

          const SizedBox(height: 22),

          // 4. System & Power
          const SectionHeader(title: '系统与低功耗'),
          FlCard(
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 14),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                // excludeFromRecents toggle
                Row(
                  children: [
                    Container(
                      width: 38,
                      height: 38,
                      decoration: BoxDecoration(
                        color: scheme.primaryContainer.withValues(alpha: 0.75),
                        borderRadius: BorderRadius.circular(12),
                      ),
                      child: Icon(
                        Icons.visibility_off_rounded,
                        size: 20,
                        color: scheme.onPrimaryContainer,
                      ),
                    ),
                    const SizedBox(width: 12),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            '隐藏后台任务',
                            style: TextStyle(
                              fontSize: 14.5,
                              fontWeight: FontWeight.w600,
                              color: scheme.onSurface,
                            ),
                          ),
                          const SizedBox(height: 2),
                          Text(
                            '开启后从系统最近任务列表隐藏（excludeFromRecents）',
                            style: TextStyle(
                              fontSize: 12,
                              color: scheme.onSurfaceVariant,
                            ),
                          ),
                        ],
                      ),
                    ),
                    Switch(
                      value: widget.config.excludeFromRecents,
                      onChanged: widget.onToggleExcludeFromRecents,
                    ),
                  ],
                ),

                Divider(
                  height: 26,
                  color: scheme.outlineVariant.withValues(alpha: 0.45),
                ),

                // LAN probe timeout slider
                Row(
                  children: [
                    Text(
                      '局域网探测超时',
                      style: TextStyle(
                        fontSize: 14.5,
                        fontWeight: FontWeight.w600,
                        color: scheme.onSurface,
                      ),
                    ),
                    const Spacer(),
                    StatusPill(
                      label: '${_lanTimeoutSlider.round()} ms',
                      color: scheme.primary,
                      showDot: false,
                      compact: true,
                    ),
                  ],
                ),
                const SizedBox(height: 4),
                Text(
                  '局域网并发 Ping 超时后自动无缝切换公网流式中转（推荐 300ms）',
                  style: TextStyle(
                    fontSize: 12,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
                Slider(
                  value: _lanTimeoutSlider,
                  min: 150,
                  max: 1000,
                  divisions: 17,
                  label: '${_lanTimeoutSlider.round()} ms',
                  onChanged: (v) => setState(() => _lanTimeoutSlider = v),
                  onChangeEnd: (v) => widget.onChangeLanTimeout(v.round()),
                ),

                Divider(
                  height: 24,
                  color: scheme.outlineVariant.withValues(alpha: 0.45),
                ),

                // Public relay large-file multipart threads slider (1..12, default 6)
                Row(
                  children: [
                    Text(
                      '公网大文件并发线程数',
                      style: TextStyle(
                        fontSize: 14.5,
                        fontWeight: FontWeight.w600,
                        color: scheme.onSurface,
                      ),
                    ),
                    const Spacer(),
                    StatusPill(
                      label: _relayThreadsSlider.round() == 6
                          ? '6 线程（默认推荐）'
                          : _relayThreadsSlider.round() == 1
                              ? '1 线程（纯单流）'
                              : '${_relayThreadsSlider.round()} 线程',
                      color: _relayThreadsSlider.round() > 8
                          ? AirClipTheme.offlineAmber
                          : scheme.primary,
                      showDot: false,
                      compact: true,
                    ),
                  ],
                ),
                const SizedBox(height: 4),
                Text(
                  '默认 6 线程，最高 12 线程。并非越高越好：过高会增加握手开销、拥塞丢包与手机发热耗电，反而可能降速。底层已智能优化：≤2 MB 小中文件直接走单流，>2 MB 才按体积阶梯并发（2–5 MB 最多 4 线程，5–15 MB 最多 6 线程，>15 MB 按设定上限并发）。',
                  style: TextStyle(
                    fontSize: 12,
                    height: 1.42,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
                Slider(
                  value: _relayThreadsSlider,
                  min: 1,
                  max: 12,
                  divisions: 11,
                  label: '${_relayThreadsSlider.round()} 线程',
                  onChanged: (v) => setState(() => _relayThreadsSlider = v),
                  onChangeEnd: (v) =>
                      widget.onChangeRelayMaxThreads(v.round()),
                ),

                if (!widget.hasNotificationPermission) ...[
                  Divider(
                    height: 20,
                    color: scheme.outlineVariant.withValues(alpha: 0.45),
                  ),
                  Row(
                    children: [
                      const Icon(
                        Icons.notifications_active_outlined,
                        color: AirClipTheme.offlineAmber,
                        size: 20,
                      ),
                      const SizedBox(width: 10),
                      const Expanded(
                        child: Text(
                          '建议授予通知权限以显示传输进度与速度',
                          style: TextStyle(fontSize: 12.5),
                        ),
                      ),
                      TextButton(
                        onPressed: widget.onRequestNotificationPermission,
                        child: const Text('授权'),
                      ),
                    ],
                  ),
                ],
              ],
            ),
          ),

          const SizedBox(height: 12),

          // Low-power architectural badge
          FlCard(
            padding: const EdgeInsets.all(16),
            color: ((widget.config.clipboardSyncEnabled ||
                        widget.receiverRunning)
                    ? AirClipTheme.p2pTeal
                    : AirClipTheme.lanGreen)
                .withValues(alpha: isDark ? 0.13 : 0.08),
            borderColor: ((widget.config.clipboardSyncEnabled ||
                        widget.receiverRunning)
                    ? AirClipTheme.p2pTeal
                    : AirClipTheme.lanGreen)
                .withValues(alpha: isDark ? 0.35 : 0.25),
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Icon(
                  (widget.config.clipboardSyncEnabled || widget.receiverRunning)
                      ? Icons.bolt_rounded
                      : Icons.eco_rounded,
                  color: (widget.config.clipboardSyncEnabled ||
                          widget.receiverRunning)
                      ? AirClipTheme.p2pTeal
                      : AirClipTheme.lanGreen,
                  size: 22,
                ),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        (widget.config.clipboardSyncEnabled ||
                                widget.receiverRunning)
                            ? '后台深度省电优化已启用'
                            : '零后台功耗模式',
                        style: TextStyle(
                          fontSize: 14,
                          fontWeight: FontWeight.w700,
                          color: (widget.config.clipboardSyncEnabled ||
                                  widget.receiverRunning)
                              ? AirClipTheme.p2pTeal
                              : AirClipTheme.lanGreen,
                        ),
                      ),
                      const SizedBox(height: 4),
                      Text(
                        (widget.config.clipboardSyncEnabled ||
                                widget.receiverRunning)
                            ? '已启用熄屏释放组播锁、纯阻塞零轮询、断网静默挂起、50 秒精简心跳与剪贴板增量去重；关闭开关即刻恢复零后台耗电'
                            : '未开启实时接收与剪贴板同步，零后台常驻心跳 · 仅在发送文件时按需启动极轻原生服务，传完即刻退出',
                        style: TextStyle(
                          fontSize: 12.5,
                          height: 1.45,
                          color: scheme.onSurface.withValues(alpha: 0.82),
                        ),
                      ),
                    ],
                  ),
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}
