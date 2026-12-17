import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../models/airclip_models.dart';
import '../theme/airclip_page_route.dart';
import '../theme/airclip_theme.dart';
import '../widgets/fl_card.dart';
import '../widgets/route_panel.dart';
import 'devices_page.dart';

const String kAirClipVersion = '1.5.1';

class _SettingsSnapshot {
  const _SettingsSnapshot({
    required this.config,
    required this.hasNotificationPermission,
    required this.serverBufferConfig,
    required this.savingServerBuffer,
  });

  final AirClipConfig config;
  final bool hasNotificationPermission;
  final ServerBufferConfig? serverBufferConfig;
  final bool savingServerBuffer;

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is _SettingsSnapshot &&
          config == other.config &&
          hasNotificationPermission == other.hasNotificationPermission &&
          serverBufferConfig == other.serverBufferConfig &&
          savingServerBuffer == other.savingServerBuffer;

  @override
  int get hashCode => Object.hash(
    config,
    hasNotificationPermission,
    serverBufferConfig,
    savingServerBuffer,
  );
}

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
  })
  onSaveServerSettings;
  final Future<void> Function(int maxOfflineMb, int ttl) onSaveVpsBufferMb;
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
  late final ValueNotifier<_SettingsSnapshot> _snapshot;

  _SettingsSnapshot _buildSnapshot() => _SettingsSnapshot(
    config: widget.config,
    hasNotificationPermission: widget.hasNotificationPermission,
    serverBufferConfig: widget.serverBufferConfig,
    savingServerBuffer: widget.savingServerBuffer,
  );

  @override
  void initState() {
    super.initState();
    _snapshot = ValueNotifier<_SettingsSnapshot>(_buildSnapshot());
  }

  @override
  void didUpdateWidget(covariant SettingsPage oldWidget) {
    super.didUpdateWidget(oldWidget);
    _snapshot.value = _buildSnapshot();
  }

  @override
  void dispose() {
    _snapshot.dispose();
    super.dispose();
  }

  String _connectionSubtitle(AirClipConfig cfg) {
    if (!cfg.isConfigured) return '未配对，点击扫码或粘贴链接';
    if (!cfg.hasServerUrl) return '纯局域网 · 已配对';
    final uri = Uri.tryParse(cfg.serverUrl.trim());
    final host = (uri != null && uri.host.isNotEmpty)
        ? uri.host
        : cfg.serverUrl.trim();
    return '已配对 · $host';
  }

  String _channelSubtitle(AirClipConfig cfg, ServerBufferConfig? buf) {
    const policyShort = '按设备配置';
    if (cfg.hasServerUrl) {
      final mb = buf?.maxOfflineMb ?? 50;
      return '$policyShort · ${cfg.relayMaxThreads} 线程 · ${mb}MB 缓冲';
    }
    return '$policyShort · ${cfg.lanProbeTimeoutMs}ms 超时';
  }

  String _generalSubtitle(AirClipConfig cfg, bool hasNotif) {
    final notif = hasNotif ? '通知已开启' : '未授通知权限';
    final share = cfg.askWhenMultiple ? '多设备弹窗' : '直发默认设备';
    return '$notif · $share';
  }

  String _themeModeLabel(ThemeMode mode) => switch (mode) {
    ThemeMode.system => '跟随系统',
    ThemeMode.dark => '深色模式',
    ThemeMode.light => '浅色模式',
  };

  void _pushSubPage(Widget page) {
    Navigator.of(
      context,
    ).push(AirClipPageRoute<void>.settings(builder: (_) => page));
  }

  Future<void> _showAboutDialog() async {
    final scheme = Theme.of(context).colorScheme;
    final deviceId = widget.config.deviceId;
    await showDialog<void>(
      context: context,
      builder: (ctx) => AlertDialog(
        contentPadding: const EdgeInsets.fromLTRB(22, 22, 22, 16),
        content: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Container(
                  width: 44,
                  height: 44,
                  decoration: BoxDecoration(
                    color: scheme.primaryContainer,
                    borderRadius: BorderRadius.circular(14),
                  ),
                  child: Icon(
                    Icons.bolt_rounded,
                    color: scheme.onPrimaryContainer,
                    size: 24,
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
                          fontSize: 19,
                          fontWeight: FontWeight.w800,
                          letterSpacing: -0.3,
                          color: scheme.onSurface,
                        ),
                      ),
                      Text(
                        'v$kAirClipVersion · 零后台跨端快传',
                        style: TextStyle(
                          fontSize: 12.5,
                          color: scheme.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
              ],
            ),
            const SizedBox(height: 16),
            Text(
              '局域网毫秒级加密直连优先，自动回落公网流式加速与离线暂存；打开即收、退出零常驻耗电。',
              style: TextStyle(
                fontSize: 13,
                height: 1.5,
                color: scheme.onSurfaceVariant,
              ),
            ),
            if (deviceId.isNotEmpty) ...[
              const SizedBox(height: 14),
              InkWell(
                borderRadius: BorderRadius.circular(12),
                onTap: () {
                  Clipboard.setData(ClipboardData(text: deviceId));
                  ScaffoldMessenger.of(context)
                    ..hideCurrentSnackBar()
                    ..showSnackBar(const SnackBar(content: Text('已复制本机设备 ID')));
                },
                child: Container(
                  width: double.infinity,
                  padding: const EdgeInsets.symmetric(
                    horizontal: 12,
                    vertical: 10,
                  ),
                  decoration: BoxDecoration(
                    color: scheme.surfaceContainerHighest.withValues(
                      alpha: 0.5,
                    ),
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Row(
                    children: [
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Text(
                              '本机设备 ID',
                              style: TextStyle(
                                fontSize: 11,
                                color: scheme.onSurfaceVariant,
                              ),
                            ),
                            const SizedBox(height: 2),
                            Text(
                              deviceId,
                              maxLines: 1,
                              overflow: TextOverflow.ellipsis,
                              style: TextStyle(
                                fontSize: 12.5,
                                fontWeight: FontWeight.w600,
                                color: scheme.onSurface,
                              ),
                            ),
                          ],
                        ),
                      ),
                      Icon(
                        Icons.copy_rounded,
                        size: 16,
                        color: scheme.onSurfaceVariant,
                      ),
                    ],
                  ),
                ),
              ),
            ],
          ],
        ),
        actions: [
          FilledButton.tonal(
            onPressed: () => Navigator.pop(ctx),
            child: const Text('好的'),
          ),
        ],
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final cfg = widget.config;

    return Scaffold(
      backgroundColor: Colors.transparent,
      appBar: AppBar(title: const Text('设置')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 4, 16, 116),
        children: [
          // Group 1: Core Connection
          const SectionHeader(title: '核心连接'),
          FlCard(
            padding: EdgeInsets.zero,
            child: Column(
              children: [
                _FlSettingsTile(
                  icon: Icons.hub_rounded,
                  accent: scheme.primary,
                  title: '连接与配对',
                  subtitle: _connectionSubtitle(cfg),
                  onTap: () => _pushSubPage(
                    _ConnectionSettingsSubPage(
                      snapshot: _snapshot,
                      onScanQr: widget.onScanQr,
                      onPastePairingUri: widget.onPastePairingUri,
                      onSaveServerSettings: widget.onSaveServerSettings,
                    ),
                  ),
                ),
                const _FlSettingsDivider(),
                _FlSettingsTile(
                  icon: Icons.alt_route_rounded,
                  accent: AirClipTheme.lanGreen,
                  title: '传输通道与性能',
                  subtitle: _channelSubtitle(cfg, widget.serverBufferConfig),
                  onTap: () => _pushSubPage(
                    _TransferChannelSubPage(
                      snapshot: _snapshot,
                      onSaveVpsBufferMb: widget.onSaveVpsBufferMb,
                      onChangeRelayMaxThreads: widget.onChangeRelayMaxThreads,
                      onChangeLanTimeout: widget.onChangeLanTimeout,
                    ),
                  ),
                ),
              ],
            ),
          ),

          const SizedBox(height: 18),

          // Group 2: Features & Experience
          const SectionHeader(title: '功能与体验'),
          FlCard(
            padding: EdgeInsets.zero,
            child: Column(
              children: [
                _FlSettingsTile(
                  icon: Icons.add_to_home_screen_rounded,
                  accent: AirClipTheme.clipboardPurple,
                  title: '剪贴板桌面快捷方式',
                  subtitle: '零后台耗电 · 添加桌面一键图标',
                  onTap: () => _pushSubPage(
                    _ShortcutsSubPage(onPinShortcut: widget.onPinShortcut),
                  ),
                ),
                const _FlSettingsDivider(),
                _FlSettingsTile(
                  icon: Icons.tune_rounded,
                  accent: AirClipTheme.relayBlue,
                  title: '通用与权限',
                  subtitle: _generalSubtitle(
                    cfg,
                    widget.hasNotificationPermission,
                  ),
                  trailing: !widget.hasNotificationPermission
                      ? Container(
                          width: 8,
                          height: 8,
                          decoration: const BoxDecoration(
                            color: AirClipTheme.offlineAmber,
                            shape: BoxShape.circle,
                          ),
                        )
                      : null,
                  onTap: () => _pushSubPage(
                    _GeneralSettingsSubPage(
                      snapshot: _snapshot,
                      onToggleAskWhenMultiple: widget.onToggleAskWhenMultiple,
                      onToggleExcludeFromRecents:
                          widget.onToggleExcludeFromRecents,
                      onRequestNotificationPermission:
                          widget.onRequestNotificationPermission,
                    ),
                  ),
                ),
                const _FlSettingsDivider(),
                _FlSettingsTile(
                  icon: Icons.palette_outlined,
                  accent: cfg.seedColor,
                  title: '外观与主题',
                  subtitle: _themeModeLabel(cfg.themeMode),
                  trailing: Container(
                    width: 18,
                    height: 18,
                    decoration: BoxDecoration(
                      color: cfg.seedColor,
                      shape: BoxShape.circle,
                      border: Border.all(
                        color: scheme.outlineVariant.withValues(alpha: 0.65),
                        width: 1.5,
                      ),
                    ),
                  ),
                  onTap: () => _pushSubPage(
                    _AppearanceSubPage(
                      snapshot: _snapshot,
                      onChangeThemeMode: widget.onChangeThemeMode,
                      onChangeSeedColor: widget.onChangeSeedColor,
                    ),
                  ),
                ),
              ],
            ),
          ),

          const SizedBox(height: 18),

          FlCard(
            padding: EdgeInsets.zero,
            child: _FlSettingsTile(
              icon: Icons.devices_rounded,
              accent: scheme.primary,
              title: '设备管理',
              subtitle: '别名与离线发送',
              onTap: () => _pushSubPage(const DevicesPage()),
            ),
          ),
          const SizedBox(height: 18),
          // Group 3: Info
          const SectionHeader(title: '信息'),
          FlCard(
            padding: EdgeInsets.zero,
            child: _FlSettingsTile(
              icon: Icons.bolt_rounded,
              accent: AirClipTheme.offlineAmber,
              title: '关于 AirClip',
              subtitle: 'v$kAirClipVersion · 零后台跨端快传',
              onTap: _showAboutDialog,
            ),
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Shared FlClash Settings List Primitives
// ---------------------------------------------------------------------------

class _FlSettingsTile extends StatelessWidget {
  const _FlSettingsTile({
    required this.icon,
    required this.accent,
    required this.title,
    required this.subtitle,
    required this.onTap,
    this.trailing,
  });

  final IconData icon;
  final Color accent;
  final String title;
  final String subtitle;
  final VoidCallback onTap;
  final Widget? trailing;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    return InkWell(
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 14),
        child: Row(
          children: [
            Container(
              width: 38,
              height: 38,
              decoration: BoxDecoration(
                color: accent.withValues(alpha: isDark ? 0.20 : 0.12),
                borderRadius: BorderRadius.circular(12),
              ),
              child: Icon(icon, size: 20, color: accent),
            ),
            const SizedBox(width: 14),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(
                    title,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: 15,
                      fontWeight: FontWeight.w600,
                      color: scheme.onSurface,
                    ),
                  ),
                  const SizedBox(height: 2),
                  Text(
                    subtitle,
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: TextStyle(
                      fontSize: 12.5,
                      color: scheme.onSurfaceVariant,
                    ),
                  ),
                ],
              ),
            ),
            if (trailing != null) ...[const SizedBox(width: 8), trailing!],
            const SizedBox(width: 6),
            Icon(
              Icons.chevron_right_rounded,
              size: 20,
              color: scheme.onSurfaceVariant.withValues(alpha: 0.55),
            ),
          ],
        ),
      ),
    );
  }
}

class _FlSettingsDivider extends StatelessWidget {
  const _FlSettingsDivider();

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Divider(
      height: 1,
      thickness: 0.8,
      indent: 68,
      endIndent: 16,
      color: scheme.outlineVariant.withValues(alpha: 0.42),
    );
  }
}

// ---------------------------------------------------------------------------
// Sub-Page 1: Connection & Pairing
// ---------------------------------------------------------------------------

class _ConnectionSettingsSubPage extends StatefulWidget {
  const _ConnectionSettingsSubPage({
    required this.snapshot,
    required this.onScanQr,
    required this.onPastePairingUri,
    required this.onSaveServerSettings,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final VoidCallback onScanQr;
  final VoidCallback onPastePairingUri;
  final Future<void> Function({
    required String serverUrl,
    required String token,
    required String deviceName,
    required String manualLanAddr,
  })
  onSaveServerSettings;

  @override
  State<_ConnectionSettingsSubPage> createState() =>
      _ConnectionSettingsSubPageState();
}

class _ConnectionSettingsSubPageState
    extends State<_ConnectionSettingsSubPage> {
  late final TextEditingController _serverCtrl;
  late final TextEditingController _tokenCtrl;
  late final TextEditingController _nameCtrl;
  late final TextEditingController _lanCtrl;
  late AirClipConfig _lastConfig;
  bool _obscureToken = true;
  bool _saving = false;

  @override
  void initState() {
    super.initState();
    _lastConfig = widget.snapshot.value.config;
    _serverCtrl = TextEditingController(text: _lastConfig.serverUrl);
    _tokenCtrl = TextEditingController(text: _lastConfig.token);
    _nameCtrl = TextEditingController(text: _lastConfig.deviceName);
    _lanCtrl = TextEditingController(text: _lastConfig.manualLanAddr);
    widget.snapshot.addListener(_handleSnapshotChanged);
  }

  void _handleSnapshotChanged() {
    final next = widget.snapshot.value.config;
    if (next.serverUrl != _lastConfig.serverUrl &&
        _serverCtrl.text != next.serverUrl) {
      _serverCtrl.text = next.serverUrl;
    }
    if (next.token != _lastConfig.token && _tokenCtrl.text != next.token) {
      _tokenCtrl.text = next.token;
    }
    if (next.deviceName != _lastConfig.deviceName &&
        _nameCtrl.text != next.deviceName) {
      _nameCtrl.text = next.deviceName;
    }
    if (next.manualLanAddr != _lastConfig.manualLanAddr &&
        _lanCtrl.text != next.manualLanAddr) {
      _lanCtrl.text = next.manualLanAddr;
    }
    _lastConfig = next;
    if (mounted) setState(() {});
  }

  @override
  void dispose() {
    widget.snapshot.removeListener(_handleSnapshotChanged);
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
    final cfg = widget.snapshot.value.config;

    return Scaffold(
      appBar: AppBar(title: const Text('连接与配对')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          const SectionHeader(title: '快速配对'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  '在电脑端托盘右键「显示配对二维码」，扫码或粘贴配对链接即可自动完成服务器与密钥配置。',
                  style: TextStyle(
                    fontSize: 12.5,
                    height: 1.45,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
                const SizedBox(height: 14),
                Row(
                  children: [
                    Expanded(
                      child: FilledButton.icon(
                        onPressed: widget.onScanQr,
                        icon: const Icon(
                          Icons.qr_code_scanner_rounded,
                          size: 18,
                        ),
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
              ],
            ),
          ),
          const SizedBox(height: 20),
          const SectionHeader(title: '服务器与本机信息'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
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
                    helperText: cfg.deviceId.isNotEmpty
                        ? '设备 ID: ${cfg.deviceId}'
                        : null,
                  ),
                ),

                const SizedBox(height: 16),
                SizedBox(
                  width: double.infinity,
                  child: FilledButton.icon(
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
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Sub-Page 2: Transfer Channel & Performance
// ---------------------------------------------------------------------------

class _TransferChannelSubPage extends StatefulWidget {
  const _TransferChannelSubPage({
    required this.snapshot,
    required this.onSaveVpsBufferMb,
    required this.onChangeRelayMaxThreads,
    required this.onChangeLanTimeout,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final Future<void> Function(int maxOfflineMb, int ttl) onSaveVpsBufferMb;
  final ValueChanged<int> onChangeRelayMaxThreads;
  final ValueChanged<int> onChangeLanTimeout;

  @override
  State<_TransferChannelSubPage> createState() =>
      _TransferChannelSubPageState();
}

class _TransferChannelSubPageState extends State<_TransferChannelSubPage> {
  int? _ttl;
  late final TextEditingController _vpsBufferCtrl;
  final FocusNode _vpsBufferFocusNode = FocusNode();
  late double _lanTimeoutSlider;
  late double _relayThreadsSlider;

  late _SettingsSnapshot _lastSnap;

  @override
  void initState() {
    super.initState();
    _lastSnap = widget.snapshot.value;
    final cfg = _lastSnap.config;

    _lanTimeoutSlider = cfg.lanProbeTimeoutMs.toDouble().clamp(150, 1000);
    _relayThreadsSlider = cfg.relayMaxThreads.toDouble().clamp(1, 12);
    _vpsBufferCtrl = TextEditingController(
      text: (_lastSnap.serverBufferConfig?.maxOfflineMb ?? 50).toString(),
    );
    widget.snapshot.addListener(_handleSnapshotChanged);
  }

  void _handleSnapshotChanged() {
    final next = widget.snapshot.value;
    final cfg = next.config;
    final prevCfg = _lastSnap.config;
    var needsRebuild = false;

    if (cfg.hasServerUrl != prevCfg.hasServerUrl) {
      needsRebuild = true;
    }
    if (cfg.lanProbeTimeoutMs != prevCfg.lanProbeTimeoutMs) {
      _lanTimeoutSlider = cfg.lanProbeTimeoutMs.toDouble().clamp(150, 1000);
      needsRebuild = true;
    }
    if (cfg.relayMaxThreads != prevCfg.relayMaxThreads) {
      _relayThreadsSlider = cfg.relayMaxThreads.toDouble().clamp(1, 12);
      needsRebuild = true;
    }
    if (next.savingServerBuffer != _lastSnap.savingServerBuffer) {
      needsRebuild = true;
    }
    if (next.serverBufferConfig?.maxOfflineMb !=
            _lastSnap.serverBufferConfig?.maxOfflineMb &&
        next.serverBufferConfig != null &&
        next.serverBufferConfig!.ok) {
      final nextText = next.serverBufferConfig!.maxOfflineMb.toString();
      if (!_vpsBufferFocusNode.hasFocus && _vpsBufferCtrl.text != nextText) {
        _vpsBufferCtrl.text = nextText;
      }
    }
    _lastSnap = next;
    if (needsRebuild && mounted) setState(() {});
  }

  @override
  void dispose() {
    widget.snapshot.removeListener(_handleSnapshotChanged);
    _vpsBufferFocusNode.dispose();
    _vpsBufferCtrl.dispose();
    super.dispose();
  }

  Future<void> _handleSaveVpsBuffer() async {
    final parsed = int.tryParse(_vpsBufferCtrl.text.trim());
    if (parsed == null || parsed < 50) {
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(const SnackBar(content: Text('VPS 缓冲上限最低为 50 MB（无上限）')));
      return;
    }
    if (_ttl != null && (_ttl! < 1 || _ttl! > 2562047)) {
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(const SnackBar(content: Text('请输入有效的保留小时数')));
      return;
    }
    await widget.onSaveVpsBufferMb(parsed, (_ttl ?? 0) * 3600);
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;

    final snap = widget.snapshot.value;
    final cfg = snap.config;
    final hasServer = cfg.hasServerUrl;

    return Scaffold(
      appBar: AppBar(title: const Text('传输通道与性能')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          const SectionHeader(title: '双向传输通道'),
          FlCard(child: RoutePanel(config: cfg, expanded: true)),
          if (hasServer) ...[
            const SizedBox(height: 20),
            const SectionHeader(title: 'VPS 离线缓冲'),
            RepaintBoundary(
              child: FlCard(
                padding: const EdgeInsets.all(16),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    TextFormField(
                      key: ValueKey(_lastSnap.serverBufferConfig?.ttlSeconds),
                      initialValue:
                          ((_lastSnap.serverBufferConfig?.ttlSeconds ??
                                      86400) ~/
                                  3600)
                              .toString(),
                      keyboardType: TextInputType.number,
                      decoration: const InputDecoration(
                        labelText: '暂存保留时间',
                        suffixText: '小时',
                        helperText: '暂停不延长保留时间，缩短期限可能清理已有文件',
                      ),
                      onChanged: (v) => _ttl = int.tryParse(v) ?? -1,
                    ),
                    const SizedBox(height: 16),
                    Text(
                      '单文件离线缓冲上限（最低 50 MB）',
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
                        height: 1.4,
                        color: scheme.onSurfaceVariant,
                      ),
                    ),
                    const SizedBox(height: 12),
                    Row(
                      children: [
                        Expanded(
                          child: TextField(
                            controller: _vpsBufferCtrl,
                            focusNode: _vpsBufferFocusNode,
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
                          onPressed: snap.savingServerBuffer
                              ? null
                              : _handleSaveVpsBuffer,
                          child: snap.savingServerBuffer
                              ? const SizedBox(
                                  width: 16,
                                  height: 16,
                                  child: CircularProgressIndicator(
                                    strokeWidth: 2,
                                  ),
                                )
                              : const Text('应用到 VPS'),
                        ),
                      ],
                    ),
                  ],
                ),
              ),
            ),
          ],

          const SizedBox(height: 20),
          const SectionHeader(title: '并发与探测调优'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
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
                  onChangeEnd: (v) => widget.onChangeRelayMaxThreads(v.round()),
                ),
                Divider(
                  height: 20,
                  color: scheme.outlineVariant.withValues(alpha: 0.42),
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
              ],
            ),
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Sub-Page 3: Desktop Clipboard Shortcuts
// ---------------------------------------------------------------------------

class _ShortcutsSubPage extends StatelessWidget {
  const _ShortcutsSubPage({required this.onPinShortcut});

  final ValueChanged<String> onPinShortcut;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    return Scaffold(
      appBar: AppBar(title: const Text('剪贴板桌面快捷方式')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Container(
                  width: 38,
                  height: 38,
                  decoration: BoxDecoration(
                    color: AirClipTheme.clipboardPurple.withValues(
                      alpha: isDark ? 0.20 : 0.12,
                    ),
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: const Icon(
                    Icons.eco_rounded,
                    size: 20,
                    color: AirClipTheme.clipboardPurple,
                  ),
                ),
                const SizedBox(width: 12),
                Expanded(
                  child: Text(
                    '添加到手机桌面后，点击图标即可一键同步最新剪贴板（支持文本与电脑截图），无需打开 App 或常驻后台；也可长按桌面 AirClip 图标直接触发。',
                    style: TextStyle(
                      fontSize: 13,
                      height: 1.5,
                      color: scheme.onSurfaceVariant,
                    ),
                  ),
                ),
              ],
            ),
          ),
          const SizedBox(height: 18),
          const SectionHeader(title: '添加桌面图标'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              children: [
                Row(
                  children: [
                    Container(
                      width: 40,
                      height: 40,
                      decoration: BoxDecoration(
                        color: scheme.primary.withValues(
                          alpha: isDark ? 0.2 : 0.12,
                        ),
                        borderRadius: BorderRadius.circular(12),
                      ),
                      child: Icon(
                        Icons.download_rounded,
                        color: scheme.primary,
                        size: 21,
                      ),
                    ),
                    const SizedBox(width: 12),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            '取电脑剪贴板',
                            style: TextStyle(
                              fontSize: 14.5,
                              fontWeight: FontWeight.w700,
                              color: scheme.onSurface,
                            ),
                          ),
                          const SizedBox(height: 2),
                          Text(
                            '一键拉取电脑最新复制的文字或截图到手机',
                            style: TextStyle(
                              fontSize: 12,
                              color: scheme.onSurfaceVariant,
                            ),
                          ),
                        ],
                      ),
                    ),
                    const SizedBox(width: 8),
                    FilledButton.tonal(
                      onPressed: () => onPinShortcut('pull'),
                      child: const Text('添加'),
                    ),
                  ],
                ),
                Divider(
                  height: 26,
                  color: scheme.outlineVariant.withValues(alpha: 0.42),
                ),
                Row(
                  children: [
                    Container(
                      width: 40,
                      height: 40,
                      decoration: BoxDecoration(
                        color: AirClipTheme.clipboardPurple.withValues(
                          alpha: isDark ? 0.2 : 0.12,
                        ),
                        borderRadius: BorderRadius.circular(12),
                      ),
                      child: const Icon(
                        Icons.upload_rounded,
                        color: AirClipTheme.clipboardPurple,
                        size: 21,
                      ),
                    ),
                    const SizedBox(width: 12),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            '发手机剪贴板',
                            style: TextStyle(
                              fontSize: 14.5,
                              fontWeight: FontWeight.w700,
                              color: scheme.onSurface,
                            ),
                          ),
                          const SizedBox(height: 2),
                          Text(
                            '一键推送手机剪贴板最新内容到电脑',
                            style: TextStyle(
                              fontSize: 12,
                              color: scheme.onSurfaceVariant,
                            ),
                          ),
                        ],
                      ),
                    ),
                    const SizedBox(width: 8),
                    FilledButton.tonal(
                      onPressed: () => onPinShortcut('push'),
                      child: const Text('添加'),
                    ),
                  ],
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Sub-Page 4: General & Permissions
// ---------------------------------------------------------------------------

class _GeneralSettingsSubPage extends StatefulWidget {
  const _GeneralSettingsSubPage({
    required this.snapshot,
    required this.onToggleAskWhenMultiple,
    required this.onToggleExcludeFromRecents,
    required this.onRequestNotificationPermission,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final ValueChanged<bool> onToggleAskWhenMultiple;
  final ValueChanged<bool> onToggleExcludeFromRecents;
  final VoidCallback onRequestNotificationPermission;

  @override
  State<_GeneralSettingsSubPage> createState() =>
      _GeneralSettingsSubPageState();
}

class _GeneralSettingsSubPageState extends State<_GeneralSettingsSubPage> {
  late bool _askWhenMultiple;
  late bool _excludeFromRecents;
  late _SettingsSnapshot _lastSnap;

  @override
  void initState() {
    super.initState();
    _lastSnap = widget.snapshot.value;
    _askWhenMultiple = _lastSnap.config.askWhenMultiple;
    _excludeFromRecents = _lastSnap.config.excludeFromRecents;
    widget.snapshot.addListener(_handleSnapshotChanged);
  }

  void _handleSnapshotChanged() {
    final next = widget.snapshot.value;
    if (next.config.askWhenMultiple != _lastSnap.config.askWhenMultiple) {
      _askWhenMultiple = next.config.askWhenMultiple;
    }
    if (next.config.excludeFromRecents != _lastSnap.config.excludeFromRecents) {
      _excludeFromRecents = next.config.excludeFromRecents;
    }
    _lastSnap = next;
    if (mounted) setState(() {});
  }

  @override
  void dispose() {
    widget.snapshot.removeListener(_handleSnapshotChanged);
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    final hasNotif = widget.snapshot.value.hasNotificationPermission;

    return Scaffold(
      appBar: AppBar(title: const Text('通用与权限')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          const SectionHeader(title: '分享与多任务'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Column(
              children: [
                Row(
                  children: [
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(
                            '≥3 台设备时分享前询问目标',
                            style: TextStyle(
                              fontSize: 14.5,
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
                      value: _askWhenMultiple,
                      onChanged: (v) {
                        HapticFeedback.selectionClick();
                        setState(() => _askWhenMultiple = v);
                        widget.onToggleAskWhenMultiple(v);
                      },
                    ),
                  ],
                ),
                Divider(
                  height: 24,
                  color: scheme.outlineVariant.withValues(alpha: 0.42),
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
                              fontSize: 14.5,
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
                      value: _excludeFromRecents,
                      onChanged: (v) {
                        HapticFeedback.selectionClick();
                        setState(() => _excludeFromRecents = v);
                        widget.onToggleExcludeFromRecents(v);
                      },
                    ),
                  ],
                ),
              ],
            ),
          ),
          const SizedBox(height: 20),
          const SectionHeader(title: '系统权限'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: Row(
              children: [
                Container(
                  width: 40,
                  height: 40,
                  decoration: BoxDecoration(
                    color:
                        (hasNotif
                                ? AirClipTheme.lanGreen
                                : AirClipTheme.offlineAmber)
                            .withValues(alpha: isDark ? 0.20 : 0.12),
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Icon(
                    hasNotif
                        ? Icons.notifications_active_rounded
                        : Icons.notifications_off_outlined,
                    size: 20,
                    color: hasNotif
                        ? AirClipTheme.lanGreen
                        : AirClipTheme.offlineAmber,
                  ),
                ),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text(
                        hasNotif ? '通知权限已开启' : '未授予通知权限',
                        style: TextStyle(
                          fontSize: 14.5,
                          fontWeight: FontWeight.w600,
                          color: scheme.onSurface,
                        ),
                      ),
                      const SizedBox(height: 2),
                      Text(
                        hasNotif
                            ? '可正常展示文件传输进度与接收完成提醒'
                            : '建议授权以便显示大文件传输进度与接收提醒',
                        style: TextStyle(
                          fontSize: 12,
                          color: scheme.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                ),
                const SizedBox(width: 8),
                if (hasNotif)
                  const StatusPill(
                    label: '已授权',
                    color: AirClipTheme.lanGreen,
                    showDot: false,
                    compact: true,
                  )
                else
                  FilledButton.tonal(
                    onPressed: widget.onRequestNotificationPermission,
                    child: const Text('授权'),
                  ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Sub-Page 5: Appearance & Theme
// ---------------------------------------------------------------------------

class _AppearanceSubPage extends StatefulWidget {
  const _AppearanceSubPage({
    required this.snapshot,
    required this.onChangeThemeMode,
    required this.onChangeSeedColor,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final ValueChanged<ThemeMode> onChangeThemeMode;
  final ValueChanged<Color> onChangeSeedColor;

  @override
  State<_AppearanceSubPage> createState() => _AppearanceSubPageState();
}

class _AppearanceSubPageState extends State<_AppearanceSubPage> {
  late ThemeMode _themeMode;
  late int _seedColorValue;
  late _SettingsSnapshot _lastSnap;

  @override
  void initState() {
    super.initState();
    _lastSnap = widget.snapshot.value;
    _themeMode = _lastSnap.config.themeMode;
    _seedColorValue = _lastSnap.config.seedColorValue;
    widget.snapshot.addListener(_handleSnapshotChanged);
  }

  void _handleSnapshotChanged() {
    final next = widget.snapshot.value;
    if (next.config.themeMode != _lastSnap.config.themeMode) {
      _themeMode = next.config.themeMode;
    }
    if (next.config.seedColorValue != _lastSnap.config.seedColorValue) {
      _seedColorValue = next.config.seedColorValue;
    }
    _lastSnap = next;
    if (mounted) setState(() {});
  }

  @override
  void dispose() {
    widget.snapshot.removeListener(_handleSnapshotChanged);
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;

    return Scaffold(
      appBar: AppBar(title: const Text('外观与主题')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          const SectionHeader(title: '深浅外观'),
          FlCard(
            padding: const EdgeInsets.all(16),
            child: SizedBox(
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
                selected: {_themeMode},
                onSelectionChanged: (set) {
                  if (set.isNotEmpty) {
                    HapticFeedback.selectionClick();
                    final next = set.first;
                    setState(() => _themeMode = next);
                    widget.onChangeThemeMode(next);
                  }
                },
              ),
            ),
          ),
          const SizedBox(height: 20),
          const SectionHeader(title: '主题强调色'),
          FlCard(
            padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 18),
            child: GridView.builder(
              shrinkWrap: true,
              physics: const NeverScrollableScrollPhysics(),
              itemCount: AirClipTheme.accentPresets.length,
              gridDelegate: const SliverGridDelegateWithFixedCrossAxisCount(
                crossAxisCount: 3,
                mainAxisSpacing: 16,
                crossAxisSpacing: 12,
                childAspectRatio: 1.15,
              ),
              itemBuilder: (context, index) {
                final preset = AirClipTheme.accentPresets[index];
                final selected = preset.color.toARGB32() == _seedColorValue;
                return InkWell(
                  borderRadius: BorderRadius.circular(16),
                  onTap: () {
                    HapticFeedback.selectionClick();
                    setState(() => _seedColorValue = preset.color.toARGB32());
                    widget.onChangeSeedColor(preset.color);
                  },
                  child: Column(
                    mainAxisAlignment: MainAxisAlignment.center,
                    children: [
                      AnimatedContainer(
                        duration: const Duration(milliseconds: 220),
                        curve: Curves.easeOutCubic,
                        width: 44,
                        height: 44,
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
                                  size: 20,
                                )
                              : null,
                        ),
                      ),
                      const SizedBox(height: 6),
                      Text(
                        preset.name,
                        maxLines: 1,
                        overflow: TextOverflow.ellipsis,
                        style: TextStyle(
                          fontSize: 12,
                          fontWeight: selected
                              ? FontWeight.w700
                              : FontWeight.w500,
                          color: selected
                              ? scheme.onSurface
                              : scheme.onSurfaceVariant,
                        ),
                      ),
                    ],
                  ),
                );
              },
            ),
          ),
        ],
      ),
    );
  }
}
