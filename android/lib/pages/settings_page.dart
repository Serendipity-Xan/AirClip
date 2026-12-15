import 'package:flutter/material.dart';

import '../models/airclip_models.dart';
import '../theme/airclip_theme.dart';
import '../widgets/fl_card.dart';

class SettingsPage extends StatefulWidget {
  const SettingsPage({
    super.key,
    required this.config,
    required this.hasNotificationPermission,
    required this.serverBufferConfig,
    required this.savingServerBuffer,
    required this.onSaveServerSettings,
    required this.onSaveVpsBufferMb,
    required this.onScanQr,
    required this.onPastePairingUri,
    required this.onPinShortcut,
    required this.onChangeThemeMode,
    required this.onChangeSeedColor,
    required this.onToggleAskWhenMultiple,
    required this.onToggleExcludeFromRecents,
    required this.onChangeLanTimeout,
    required this.onChangeRelayMaxThreads,
    required this.onRequestNotificationPermission,
  });

  final AirClipConfig config;
  final bool hasNotificationPermission;
  final ServerBufferConfig? serverBufferConfig;
  final bool savingServerBuffer;
  final Future<void> Function({
    required String serverUrl,
    required String token,
    required String deviceName,
    required String manualLanAddr,
  }) onSaveServerSettings;
  final Future<void> Function(int maxOfflineMb) onSaveVpsBufferMb;
  final VoidCallback onScanQr;
  final VoidCallback onPastePairingUri;
  final ValueChanged<String> onPinShortcut; // "pull" | "push"
  final ValueChanged<ThemeMode> onChangeThemeMode;
  final ValueChanged<Color> onChangeSeedColor;
  final ValueChanged<bool> onToggleAskWhenMultiple;
  final ValueChanged<bool> onToggleExcludeFromRecents;
  final ValueChanged<int> onChangeLanTimeout;
  final ValueChanged<int> onChangeRelayMaxThreads;
  final VoidCallback onRequestNotificationPermission;

  @override
  State<SettingsPage> createState() => _SettingsPageState();
}

class _SettingsPageState extends State<SettingsPage> {
  late final TextEditingController _serverCtrl;
  late final TextEditingController _tokenCtrl;
  late final TextEditingController _nameCtrl;
  late final TextEditingController _lanCtrl;
  late final TextEditingController _vpsBufferCtrl;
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
    _vpsBufferCtrl = TextEditingController(
      text: (widget.serverBufferConfig?.maxOfflineMb ?? 50).toString(),
    );
    _lanTimeoutSlider =
        widget.config.lanProbeTimeoutMs.toDouble().clamp(150, 1000);
    _relayThreadsSlider =
        widget.config.relayMaxThreads.toDouble().clamp(1, 12);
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
    if (oldWidget.serverBufferConfig?.maxOfflineMb !=
            widget.serverBufferConfig?.maxOfflineMb &&
        widget.serverBufferConfig != null &&
        widget.serverBufferConfig!.ok) {
      _vpsBufferCtrl.text = widget.serverBufferConfig!.maxOfflineMb.toString();
    }
  }

  @override
  void dispose() {
    _serverCtrl.dispose();
    _tokenCtrl.dispose();
    _nameCtrl.dispose();
    _lanCtrl.dispose();
    _vpsBufferCtrl.dispose();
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

  Future<void> _handleSaveVpsBuffer() async {
    final parsed = int.tryParse(_vpsBufferCtrl.text.trim());
    if (parsed == null || parsed < 50) {
      ScaffoldMessenger.of(context).showSnackBar(
        const SnackBar(content: Text('VPS 缓冲上限最低为 50 MB（无上限）')),
      );
      return;
    }
    await widget.onSaveVpsBufferMb(parsed);
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final hasServer = widget.config.serverUrl.trim().isNotEmpty;

    return Scaffold(
      backgroundColor: Colors.transparent,
      appBar: AppBar(title: const Text('设置')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 4, 16, 32),
        children: [
          // 1. Connection & Pairing
          const SectionHeader(title: '连接与配对'),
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
                        icon: const Icon(Icons.qr_code_scanner_rounded, size: 18),
                        label: const Text('扫码配对'),
                      ),
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: OutlinedButton.icon(
                        onPressed: widget.onPastePairingUri,
                        icon: const Icon(Icons.link_rounded, size: 18),
                        label: const Text('粘贴链接'),
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 14),
                TextField(
                  controller: _serverCtrl,
                  keyboardType: TextInputType.url,
                  decoration: const InputDecoration(
                    labelText: '服务器地址（留空即纯局域网直连）',
                    hintText: 'https://clip.example.com/airclip',
                    prefixIcon: Icon(Icons.cloud_outlined),
                  ),
                ),
                const SizedBox(height: 12),
                TextField(
                  controller: _tokenCtrl,
                  obscureText: _obscureToken,
                  decoration: InputDecoration(
                    labelText: '共享密钥 (Token)',
                    hintText: '扫码自动填入',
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
                    labelText: '本机名称',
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
                const SizedBox(height: 14),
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
                        : const Icon(Icons.save_rounded, size: 18),
                    label: Text(_saving ? '保存并探测中...' : '保存并测试连接'),
                  ),
                ),
              ],
            ),
          ),

          const SizedBox(height: 20),

          // 2. Desktop Shortcuts (Zero background)
          const SectionHeader(title: '剪贴板桌面快捷方式（零后台耗电）'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  '添加到手机桌面后，点击即可直接同步最新剪贴板（支持文本与电脑截图），无需打开 App 或常驻后台；也可长按桌面 AirClip 图标直接触发。',
                  style: TextStyle(
                    fontSize: 12.5,
                    height: 1.45,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
                const SizedBox(height: 12),
                Row(
                  children: [
                    Expanded(
                      child: FilledButton.tonalIcon(
                        onPressed: () => widget.onPinShortcut('pull'),
                        icon: const Icon(Icons.download_rounded, size: 18),
                        label: const Text('取电脑剪贴板'),
                      ),
                    ),
                    const SizedBox(width: 10),
                    Expanded(
                      child: FilledButton.tonalIcon(
                        onPressed: () => widget.onPinShortcut('push'),
                        icon: const Icon(Icons.upload_rounded, size: 18),
                        label: const Text('发手机剪贴板'),
                      ),
                    ),
                  ],
                ),
              ],
            ),
          ),

          const SizedBox(height: 20),

          // 3. Transfer & VPS Buffer
          const SectionHeader(title: '传输与缓冲'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                if (hasServer) ...[
                  Text(
                    'VPS 离线缓冲单文件上限（下限 50 MB，无上限）',
                    style: TextStyle(
                      fontSize: 14,
                      fontWeight: FontWeight.w600,
                      color: scheme.onSurface,
                    ),
                  ),
                  const SizedBox(height: 4),
                  Text(
                    '手机离线时，不超过此大小的文件会先暂存在 VPS，打开 App 首页即自动拉取。',
                    style: TextStyle(
                      fontSize: 12,
                      color: scheme.onSurfaceVariant,
                    ),
                  ),
                  const SizedBox(height: 10),
                  Row(
                    children: [
                      Expanded(
                        child: TextField(
                          controller: _vpsBufferCtrl,
                          keyboardType: TextInputType.number,
                          decoration: const InputDecoration(
                            labelText: '缓冲大小 (MB)',
                            hintText: '最低 50',
                            suffixText: 'MB',
                            isDense: true,
                          ),
                        ),
                      ),
                      const SizedBox(width: 10),
                      FilledButton.tonal(
                        onPressed: widget.savingServerBuffer
                            ? null
                            : _handleSaveVpsBuffer,
                        child: widget.savingServerBuffer
                            ? const SizedBox(
                                width: 16,
                                height: 16,
                                child: CircularProgressIndicator(strokeWidth: 2),
                              )
                            : const Text('应用到 VPS'),
                      ),
                    ],
                  ),
                  Divider(
                    height: 26,
                    color: scheme.outlineVariant.withValues(alpha: 0.45),
                  ),
                ],
                Row(
                  children: [
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            '≥3 台设备时分享前询问目标',
                            style: TextStyle(
                              fontSize: 14,
                              fontWeight: FontWeight.w600,
                              color: scheme.onSurface,
                            ),
                          ),
                          const SizedBox(height: 2),
                          Text(
                            '关闭后系统分享直接发往默认设备',
                            style: TextStyle(
                              fontSize: 12,
                              color: scheme.onSurfaceVariant,
                            ),
                          ),
                        ],
                      ),
                    ),
                    Switch(
                      value: widget.config.askWhenMultiple,
                      onChanged: widget.onToggleAskWhenMultiple,
                    ),
                  ],
                ),
                Divider(
                  height: 24,
                  color: scheme.outlineVariant.withValues(alpha: 0.45),
                ),
                Row(
                  children: [
                    Text(
                      '局域网探测超时',
                      style: TextStyle(
                        fontSize: 14,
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
                  height: 20,
                  color: scheme.outlineVariant.withValues(alpha: 0.45),
                ),
                Row(
                  children: [
                    Text(
                      '公网大文件并发线程',
                      style: TextStyle(
                        fontSize: 14,
                        fontWeight: FontWeight.w600,
                        color: scheme.onSurface,
                      ),
                    ),
                    const Spacer(),
                    StatusPill(
                      label: '${_relayThreadsSlider.round()} 线程',
                      color: _relayThreadsSlider.round() > 8
                          ? AirClipTheme.offlineAmber
                          : scheme.primary,
                      showDot: false,
                      compact: true,
                    ),
                  ],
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
              ],
            ),
          ),

          const SizedBox(height: 20),

          // 4. Appearance & System
          const SectionHeader(title: '外观与系统'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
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
                const SizedBox(height: 16),
                Row(
                  mainAxisAlignment: MainAxisAlignment.spaceBetween,
                  children: AirClipTheme.accentPresets.map((preset) {
                    final selected =
                        preset.color.toARGB32() == widget.config.seedColorValue;
                    return GestureDetector(
                      onTap: () => widget.onChangeSeedColor(preset.color),
                      child: AnimatedContainer(
                        duration: const Duration(milliseconds: 200),
                        width: 40,
                        height: 40,
                        padding: const EdgeInsets.all(3),
                        decoration: BoxDecoration(
                          shape: BoxShape.circle,
                          border: Border.all(
                            color: selected ? preset.color : Colors.transparent,
                            width: 2.2,
                          ),
                        ),
                        child: Container(
                          decoration: BoxDecoration(
                            color: preset.color,
                            shape: BoxShape.circle,
                          ),
                          child: selected
                              ? const Icon(
                                  Icons.check_rounded,
                                  color: Colors.white,
                                  size: 18,
                                )
                              : null,
                        ),
                      ),
                    );
                  }).toList(),
                ),
                Divider(
                  height: 26,
                  color: scheme.outlineVariant.withValues(alpha: 0.45),
                ),
                Row(
                  children: [
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            '从最近任务列表隐藏',
                            style: TextStyle(
                              fontSize: 14,
                              fontWeight: FontWeight.w600,
                              color: scheme.onSurface,
                            ),
                          ),
                          const SizedBox(height: 2),
                          Text(
                            '开启后系统多任务界面不显示 AirClip 卡片',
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
                          '建议授予通知权限以显示传输进度与接收提醒',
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
        ],
      ),
    );
  }
}
