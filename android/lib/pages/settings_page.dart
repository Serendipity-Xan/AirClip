import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../models/airclip_models.dart';
import '../services/native_bridge.dart';
import '../theme/airclip_page_route.dart';
import '../theme/airclip_theme.dart';
import '../widgets/background_online_card.dart';
import '../widgets/fl_card.dart';
import '../widgets/theme_mode_picker.dart';
import '../widgets/route_panel.dart';
import 'devices_page.dart';

const String kAirClipVersion = '1.8.0';

class _SettingsSnapshot {
  const _SettingsSnapshot({
    required this.config,
    required this.hasNotificationPermission,
    this.overlayAllowed,
    required this.serverBufferConfig,
    required this.savingServerBuffer,
  });

  final AirClipConfig config;
  final bool hasNotificationPermission;
  final bool? overlayAllowed;
  final ServerBufferConfig? serverBufferConfig;
  final bool savingServerBuffer;

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is _SettingsSnapshot &&
          config == other.config &&
          hasNotificationPermission == other.hasNotificationPermission &&
          overlayAllowed == other.overlayAllowed &&
          serverBufferConfig == other.serverBufferConfig &&
          savingServerBuffer == other.savingServerBuffer;

  @override
  int get hashCode => Object.hash(
    config,
    hasNotificationPermission,
    overlayAllowed,
    serverBufferConfig,
    savingServerBuffer,
  );
}

class SettingsPage extends StatefulWidget {
  const SettingsPage({
    super.key,
    required this.config,
    required this.hasNotificationPermission,
    this.overlayAllowed,
    required this.serverBufferConfig,
    required this.savingServerBuffer,
    this.onDeviceRemoved,
    required this.onSaveDeviceName,
    required this.onSaveServerSettings,
    required this.onSaveVpsBufferMb,
    required this.onScanQr,
    required this.onPastePairingUri,
    required this.onPinShortcut,
    required this.onChangeThemeMode,
    required this.onChangeSeedColor,
    required this.onChoosePinnedDevice,
    this.onDeviceEdited,
    this.onPullFromDevice,
    required this.onToggleExcludeFromRecents,
    required this.onChangeLanTimeout,
    required this.onChangeRelayMaxThreads,
    required this.onRequestNotificationPermission,
  });

  final AirClipConfig config;
  final bool hasNotificationPermission;
  final bool? overlayAllowed;
  final ServerBufferConfig? serverBufferConfig;
  final bool savingServerBuffer;
  final Future<void> Function(String name) onSaveDeviceName;
  final Future<void> Function({
    required String serverUrl,
    required String token,
  })
  onSaveServerSettings;
  final Future<void> Function(int maxOfflineMb, int ttl) onSaveVpsBufferMb;
  final VoidCallback onScanQr;
  final VoidCallback onPastePairingUri;
  final ValueChanged<String> onPinShortcut; // "pull" | "push"
  final ValueChanged<ThemeMode> onChangeThemeMode;
  final ValueChanged<Color> onChangeSeedColor;
  final VoidCallback onChoosePinnedDevice;
  final VoidCallback? onDeviceEdited;
  final Future<void> Function(DeviceInfo)? onPullFromDevice;
  final ValueChanged<bool> onToggleExcludeFromRecents;
  final ValueChanged<int> onChangeLanTimeout;
  final ValueChanged<int> onChangeRelayMaxThreads;
  final VoidCallback onRequestNotificationPermission;
  final ValueChanged<String>? onDeviceRemoved;

  @override
  State<SettingsPage> createState() => SettingsPageState();
}

class SettingsPageState extends State<SettingsPage> {
  void openNetworkSettings() => _pushSubPage(
    _TransferChannelSubPage(
      snapshot: _snapshot,
      onSaveServerSettings: widget.onSaveServerSettings,
      onSaveVpsBufferMb: widget.onSaveVpsBufferMb,
      onChangeRelayMaxThreads: widget.onChangeRelayMaxThreads,
      onChangeLanTimeout: widget.onChangeLanTimeout,
    ),
  );

  late final ValueNotifier<_SettingsSnapshot> _snapshot;

  _SettingsSnapshot _buildSnapshot() => _SettingsSnapshot(
    config: widget.config,
    hasNotificationPermission: widget.hasNotificationPermission,
    overlayAllowed: widget.overlayAllowed,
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
    // The open settings route is a sibling in Navigator's overlay. Notify it
    // after this build so its listeners can update safely.
    if (_snapshot.value != _buildSnapshot()) {
      WidgetsBinding.instance.addPostFrameCallback((_) {
        if (mounted) _snapshot.value = _buildSnapshot();
      });
    }
  }

  @override
  void dispose() {
    _snapshot.dispose();
    super.dispose();
  }

  String _channelSubtitle(AirClipConfig cfg) {
    final server = cfg.invalidServerUrl
        ? '服务器地址无效'
        : !cfg.hasServerUrl
        ? '未配置服务器'
        : RoutePanel.state.value['disconnect'] == true
        ? '已断开服务器'
        : '已配置服务器';
    return '$server · 探测 ${cfg.lanProbeTimeoutMs} ms · ${cfg.relayMaxThreads} 线程';
  }

  String _themeModeLabel(ThemeMode mode) => switch (mode) {
    ThemeMode.system => '跟随系统',
    ThemeMode.dark => '深色模式',
    ThemeMode.light => '浅色模式',
  };

  void _pushSubPage(Widget page) {
    Navigator.of(context).push(
      AirClipPageRoute<void>.settings(
        builder: (ctx) => CallbackShortcuts(
          bindings: {
            const SingleActivator(LogicalKeyboardKey.escape): () =>
                Navigator.of(ctx).maybePop(),
          },
          child: Focus(autofocus: true, child: page),
        ),
      ),
    );
  }

  Future<void> _showAboutDialog() async {
    final scheme = Theme.of(context).colorScheme;
    final deviceId = widget.config.deviceId;
    await showDialog<void>(
      context: context,
      builder: (ctx) => AlertDialog(
        scrollable: true,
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
                        'v$kAirClipVersion · 跨端快传',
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
              '优先局域网，再按通道设置尝试 P2P。等待直连最多 15 秒，只有本批确认后才会上传到服务器。',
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
                              '本机设备 ID（点按复制完整 ID）',
                              style: TextStyle(
                                fontSize: 11,
                                color: scheme.onSurfaceVariant,
                              ),
                            ),
                            const SizedBox(height: 2),
                            Text(
                              _shortId(deviceId),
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
          const SizedBox(height: 8),
          FlCard(
            padding: EdgeInsets.zero,
            child: Column(
              children: [
                _FlSettingsTile(
                  icon: Icons.hub_rounded,
                  accent: scheme.primary,
                  title: '本机与设备',
                  subtitle:
                      '${cfg.isConfigured ? '已配对' : '未配对'} · ${cfg.deviceName}',
                  onTap: () => _pushSubPage(
                    _DeviceSettings(
                      snapshot: _snapshot,
                      onScanQr: widget.onScanQr,
                      onPastePairingUri: widget.onPastePairingUri,
                      onSaveDeviceName: widget.onSaveDeviceName,
                      onChoosePinnedDevice: widget.onChoosePinnedDevice,
                      onDeviceEdited: widget.onDeviceEdited,
                      onDeviceRemoved: widget.onDeviceRemoved,
                      onPullFromDevice: widget.onPullFromDevice,
                    ),
                  ),
                ),
                const _FlSettingsDivider(),

                _FlSettingsTile(
                  icon: Icons.alt_route_rounded,
                  accent: AirClipTheme.lanGreen,
                  title: '网络与传输',
                  subtitle: _channelSubtitle(cfg),
                  onTap: openNetworkSettings,
                ),
              ],
            ),
          ),

          const SizedBox(height: 18),

          FlCard(
            padding: EdgeInsets.zero,
            child: Column(
              children: [
                _FlSettingsTile(
                  icon: Icons.add_to_home_screen_rounded,
                  accent: AirClipTheme.clipboardPurple,
                  title: '剪贴板',
                  subtitle: '${_overlayLabel(widget.overlayAllowed)} · 桌面一键收发',
                  onTap: () => _pushSubPage(
                    _ShortcutsSubPage(
                      snapshot: _snapshot,
                      onPinShortcut: widget.onPinShortcut,
                    ),
                  ),
                ),
                const _FlSettingsDivider(),
                _FlSettingsTile(
                  icon: Icons.tune_rounded,
                  accent: AirClipTheme.relayBlue,
                  title: '系统与权限',
                  subtitle:
                      '${_overlayLabel(widget.overlayAllowed)} · ${cfg.excludeFromRecents ? '最近任务隐藏' : '最近任务显示'}',
                  onTap: () => _pushSubPage(
                    _GeneralSettingsSubPage(
                      snapshot: _snapshot,
                      onToggleExcludeFromRecents:
                          widget.onToggleExcludeFromRecents,
                    ),
                  ),
                ),
                const _FlSettingsDivider(),
                _FlSettingsTile(
                  icon: Icons.palette_outlined,
                  accent: cfg.seedColor,
                  title: '通知与外观',
                  subtitle:
                      '${widget.hasNotificationPermission ? '通知已开启' : '通知未开启'} · ${_themeModeLabel(cfg.themeMode)}',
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
                      onRequestNotificationPermission:
                          widget.onRequestNotificationPermission,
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
              icon: Icons.bolt_rounded,
              accent: AirClipTheme.offlineAmber,
              title: '关于',
              subtitle: 'v$kAirClipVersion · 跨端快传',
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
                    maxLines: 2,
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
String _shortId(String id) =>
    id.length > 4 ? '…${id.substring(id.length - 4)}' : id;

String _overlayLabel(bool? allowed) => switch (allowed) {
  true => '跨应用弹窗已授权',
  false => '跨应用弹窗未授权',
  null => '弹窗权限未知',
};

class _OverlayPermission extends StatelessWidget {
  const _OverlayPermission(this.snapshot);
  final ValueListenable<_SettingsSnapshot> snapshot;

  Future<void> _open(BuildContext context) async {
    try {
      if (await NativeBridge.openOverlaySettings()) return;
    } on PlatformException {
      // Some OEMs do not expose an activity for the per-app permission.
    } on MissingPluginException {
      // Show the manual path below.
    }
    if (context.mounted) {
      ScaffoldMessenger.of(context).showSnackBar(
        const SnackBar(
          content: Text('无法打开权限页，请在系统设置中搜索「显示在其他应用上层」，选择 AirClip。'),
        ),
      );
    }
  }

  @override
  Widget build(BuildContext context) =>
      ValueListenableBuilder<_SettingsSnapshot>(
        valueListenable: snapshot,
        builder: (context, snap, _) => FlCard(
          padding: EdgeInsets.zero,
          child: _FlSettingsTile(
            title: '显示在其他应用上层',
            icon: Icons.picture_in_picture_alt_rounded,
            accent: Theme.of(context).colorScheme.primary,
            subtitle: '${_overlayLabel(snap.overlayAllowed)} · 前往系统设置',
            onTap: () => _open(context),
          ),
        ),
      );
}

// 本机与设备
// ---------------------------------------------------------------------------

class _DeviceSettings extends StatefulWidget {
  const _DeviceSettings({
    required this.snapshot,
    required this.onScanQr,
    required this.onPastePairingUri,
    required this.onSaveDeviceName,
    required this.onChoosePinnedDevice,
    this.onDeviceEdited,
    this.onDeviceRemoved,
    this.onPullFromDevice,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final VoidCallback onScanQr;
  final VoidCallback onPastePairingUri;
  final Future<void> Function(String name) onSaveDeviceName;
  final VoidCallback onChoosePinnedDevice;
  final VoidCallback? onDeviceEdited;
  final ValueChanged<String>? onDeviceRemoved;
  final Future<void> Function(DeviceInfo)? onPullFromDevice;

  @override
  State<_DeviceSettings> createState() => _DeviceSettingsState();
}

class _DeviceSettingsState extends State<_DeviceSettings> {
  late final TextEditingController _nameCtrl;
  late AirClipConfig _lastConfig;
  bool _saving = false;

  @override
  void initState() {
    super.initState();
    _lastConfig = widget.snapshot.value.config;
    _nameCtrl = TextEditingController(text: _lastConfig.deviceName);
    widget.snapshot.addListener(_handleSnapshotChanged);
  }

  void _handleSnapshotChanged() {
    final next = widget.snapshot.value.config;
    if (next.deviceName != _lastConfig.deviceName &&
        _nameCtrl.text == _lastConfig.deviceName) {
      _nameCtrl.text = next.deviceName;
    }
    _lastConfig = next;
    if (mounted) setState(() {});
  }

  @override
  void dispose() {
    widget.snapshot.removeListener(_handleSnapshotChanged);
    _nameCtrl.dispose();
    super.dispose();
  }

  Future<void> _handleSave() async {
    setState(() => _saving = true);
    try {
      await widget.onSaveDeviceName(_nameCtrl.text.trim());
    } finally {
      if (mounted) setState(() => _saving = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final cfg = widget.snapshot.value.config;

    return Scaffold(
      appBar: AppBar(title: const Text('本机与设备')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          FlCard(
            child: Column(
              children: [
                TextField(
                  controller: _nameCtrl,
                  decoration: const InputDecoration(
                    labelText: '本机名称',
                    prefixIcon: Icon(Icons.smartphone_rounded),
                  ),
                ),
                const SizedBox(height: 10),
                SizedBox(
                  width: double.infinity,
                  child: FilledButton.tonal(
                    onPressed: _saving ? null : _handleSave,
                    child: Text(_saving ? '正在保存' : '保存本机名称'),
                  ),
                ),
              ],
            ),
          ),
          const SizedBox(height: 16),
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
          if (cfg.isConfigured) ...[
            FlCard(
              padding: EdgeInsets.zero,
              child: _FlSettingsTile(
                icon: Icons.push_pin_outlined,
                accent: scheme.primary,
                title: '置顶设备',
                subtitle:
                    '${cfg.defaultTargetId.isEmpty ? '未置顶' : _shortId(cfg.defaultTargetId)} · 仅影响排序，多台设备仍需选择',
                onTap: widget.onChoosePinnedDevice,
              ),
            ),
            const SizedBox(height: 12),
          ],
          FlCard(
            padding: const EdgeInsets.only(bottom: 12),
            child: DevicesPage(
              embedded: true,
              key: ValueKey(cfg),
              onRemoved: widget.onDeviceRemoved,
              onEdited: widget.onDeviceEdited,
              onPull: widget.onPullFromDevice,
            ),
          ),
        ],
      ),
    );
  }
}

class _ServerForm extends StatefulWidget {
  const _ServerForm({required this.config, required this.onSave});
  final AirClipConfig config;
  final Future<void> Function({
    required String serverUrl,
    required String token,
  })
  onSave;

  @override
  State<_ServerForm> createState() => _ServerFormState();
}

class _ServerFormState extends State<_ServerForm> {
  late final _serverCtrl = TextEditingController(text: widget.config.serverUrl);
  late final _tokenCtrl = TextEditingController(text: widget.config.token);
  bool _obscureToken = true;
  bool _saving = false;

  @override
  void didUpdateWidget(_ServerForm oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.config.token != oldWidget.config.token ||
        widget.config.serverUrl != oldWidget.config.serverUrl) {
      _serverCtrl.text = widget.config.serverUrl;
      _tokenCtrl.text = widget.config.token;
      _obscureToken = true;
    }
  }

  @override
  void dispose() {
    _serverCtrl.dispose();
    _tokenCtrl.dispose();
    super.dispose();
  }

  Future<void> _handleSave() async {
    setState(() => _saving = true);
    try {
      await widget.onSave(
        serverUrl: _serverCtrl.text.trim(),
        token: _tokenCtrl.text.trim(),
      );
    } on PlatformException {
      if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(const SnackBar(content: Text('无法保存网络配置，请重试')));
      }
    } finally {
      if (mounted) setState(() => _saving = false);
    }
  }

  @override
  Widget build(BuildContext context) => FlCard(
    padding: const EdgeInsets.all(16),
    child: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        TextField(
          controller: _serverCtrl,
          keyboardType: TextInputType.url,
          decoration: InputDecoration(
            errorText: widget.config.invalidServerUrl
                ? '已保存的服务器地址无效，公网已停用。请填写 HTTP(S) 地址，可含端口和路径，不能含账号、查询参数或片段。'
                : null,
            errorMaxLines: 5,
            labelText: '服务器地址（留空停用公网）',
            hintText: 'https://clip.example.com/airclip',
            prefixIcon: const Icon(Icons.cloud_outlined),
          ),
        ),
        const SizedBox(height: 12),
        TextField(
          controller: _tokenCtrl,
          obscureText: _obscureToken,
          autocorrect: false,
          enableSuggestions: false,
          decoration: InputDecoration(
            labelText: '共享密钥 (Token)',
            hintText: '扫码自动填入',
            prefixIcon: const Icon(Icons.key_rounded),
            suffixIcon: IconButton(
              tooltip: _obscureToken ? '显示密钥' : '隐藏密钥',
              onPressed: () => setState(() => _obscureToken = !_obscureToken),
              icon: Icon(
                _obscureToken
                    ? Icons.visibility_outlined
                    : Icons.visibility_off_outlined,
              ),
            ),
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
  );
}

// ---------------------------------------------------------------------------
// Sub-Page 2: Transfer Channel & Performance
// ---------------------------------------------------------------------------

class _TransferChannelSubPage extends StatefulWidget {
  const _TransferChannelSubPage({
    required this.snapshot,
    required this.onSaveServerSettings,
    required this.onSaveVpsBufferMb,
    required this.onChangeRelayMaxThreads,
    required this.onChangeLanTimeout,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final Future<void> Function({
    required String serverUrl,
    required String token,
  })
  onSaveServerSettings;
  final Future<void> Function(int maxOfflineMb, int ttl) onSaveVpsBufferMb;
  final ValueChanged<int> onChangeRelayMaxThreads;
  final ValueChanged<int> onChangeLanTimeout;

  @override
  State<_TransferChannelSubPage> createState() =>
      _TransferChannelSubPageState();
}

class _TransferChannelSubPageState extends State<_TransferChannelSubPage> {
  final _serverSection = GlobalKey();
  final _routeSection = GlobalKey();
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

    if (cfg.serverUrl != prevCfg.serverUrl || cfg.token != prevCfg.token) {
      _ttl = null;
      _vpsBufferCtrl.text = (next.serverBufferConfig?.maxOfflineMb ?? 50)
          .toString();
      needsRebuild = true;
    }
    if (next.serverBufferConfig != _lastSnap.serverBufferConfig) {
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
      appBar: AppBar(title: const Text('网络与传输')),
      body: SingleChildScrollView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            KeyedSubtree(
              key: _serverSection,
              child: const SectionHeader(title: '服务器与共享密钥'),
            ),
            _ServerForm(config: cfg, onSave: widget.onSaveServerSettings),
            const SizedBox(height: 20),
            const SectionHeader(title: '双向传输通道'),
            FlCard(child: RoutePanel(
              key: _routeSection,
              config: cfg,
              expanded: true,
              onConfigureServer: () {
                final target = cfg.hasServerUrl ? _routeSection : _serverSection;
                final section = target.currentContext;
                if (section != null) {
                  Scrollable.ensureVisible(section, alignment: cfg.hasServerUrl ? 1 : 0);
                }
              },
            )),
            if (hasServer && cfg.isConfigured) ...[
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
                          helperMaxLines: 3,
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
                        '此上限仅限制服务器暂存大小。发送端仍需为本批单独确认公网暂存。',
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
                  Wrap(
                    alignment: WrapAlignment.spaceBetween,
                    children: [
                      Text(
                        '公网大文件并发线程',
                        style: TextStyle(
                          fontSize: 14,
                          fontWeight: FontWeight.w600,
                          color: scheme.onSurface,
                        ),
                      ),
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
                  Divider(
                    height: 20,
                    color: scheme.outlineVariant.withValues(alpha: 0.42),
                  ),
                  Wrap(
                    alignment: WrapAlignment.spaceBetween,
                    children: [
                      Text(
                        '局域网探测超时',
                        style: TextStyle(
                          fontSize: 14,
                          fontWeight: FontWeight.w600,
                          color: scheme.onSurface,
                        ),
                      ),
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
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Sub-Page 3: Desktop Clipboard Shortcuts
// ---------------------------------------------------------------------------

class _ShortcutsSubPage extends StatefulWidget {
  const _ShortcutsSubPage({
    required this.snapshot,
    required this.onPinShortcut,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final ValueChanged<String> onPinShortcut;

  @override
  State<_ShortcutsSubPage> createState() => _ShortcutsState();
}

class _ShortcutsState extends State<_ShortcutsSubPage>
    with WidgetsBindingObserver {
  bool? _supported;
  bool _checkFailed = false;
  int _read = 0;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _refresh();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) _refresh();
  }

  Future<void> _refresh() async {
    final read = ++_read;
    bool? supported;
    try {
      supported = await NativeBridge.isPinShortcutSupported();
    } catch (_) {
      // A failed launcher query is not proof that pinning is unsupported.
    }
    if (!mounted || read != _read) return;
    setState(() {
      _supported = supported;
      _checkFailed = supported == null;
    });
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;

    return Scaffold(
      appBar: AppBar(title: const Text('剪贴板')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          const SectionHeader(title: '电脑拉取授权'),
          const FlCard(
            child: Text(
              '手机解锁且 AirClip 主窗口正在使用时，可直接响应已授权电脑的请求。'
              '使用其他应用时，请在弹窗中选择同意或取消。锁屏时请先解锁，未见弹窗请及时打开 AirClip 确认。'
              '通常最多等待 20 秒，旧版公网通道最多 6 秒，以实际倒计时为准。',
            ),
          ),
          const SizedBox(height: 10),
          _OverlayPermission(widget.snapshot),
          const SizedBox(height: 18),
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
                    '点击桌面快捷方式或长按 AirClip 图标即可发起操作。有多台设备且未设默认拉取来源时，请先选择来源。'
                    '添加图标不会读写剪贴板。若桌面未显示，请检查 AirClip 的“创建桌面快捷方式”权限，部分手机在“其他权限”中。',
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
          if (_checkFailed)
            FlCard(
              child: TextButton(
                onPressed: _refresh,
                child: const Text('未能确认桌面支持情况，点此重试'),
              ),
            )
          else if (_supported != true)
            FlCard(
              child: Text(
                _supported == null
                    ? '正在检查桌面支持情况'
                    : '当前桌面不支持直接添加图标，可尝试长按 AirClip 图标。',
              ),
            )
          else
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
                              '拉取剪贴板',
                              style: TextStyle(
                                fontSize: 14.5,
                                fontWeight: FontWeight.w700,
                                color: scheme.onSurface,
                              ),
                            ),
                            const SizedBox(height: 2),
                            Text(
                              '从其他设备拉取',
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
                        onPressed: () => widget.onPinShortcut('pull'),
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
                        onPressed: () => widget.onPinShortcut('push'),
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
    required this.onToggleExcludeFromRecents,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final ValueChanged<bool> onToggleExcludeFromRecents;

  @override
  State<_GeneralSettingsSubPage> createState() =>
      _GeneralSettingsSubPageState();
}

class _GeneralSettingsSubPageState extends State<_GeneralSettingsSubPage> {
  late bool _excludeFromRecents;
  late _SettingsSnapshot _lastSnap;

  @override
  void initState() {
    super.initState();
    _lastSnap = widget.snapshot.value;
    _excludeFromRecents = _lastSnap.config.excludeFromRecents;
    widget.snapshot.addListener(_handleSnapshotChanged);
  }

  void _handleSnapshotChanged() {
    final next = widget.snapshot.value;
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
    return Scaffold(
      appBar: AppBar(title: const Text('系统与权限')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          const SectionHeader(title: '跨应用弹窗'),
          _OverlayPermission(widget.snapshot),
          const Padding(
            padding: EdgeInsets.fromLTRB(12, 8, 12, 14),
            child: Text(
              '允许后，电脑请求拉取剪贴板时，AirClip 会尝试在当前应用上方请求确认。部分系统还需允许后台弹窗。未见弹窗时，请在倒计时内解锁并打开 AirClip。',
            ),
          ),
          const SectionHeader(title: '多任务'),
          const BackgroundOnlineCard(),
          const SizedBox(height: 12),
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
        ],
      ),
    );
  }
}

class _NotificationCard extends StatelessWidget {
  const _NotificationCard(this.hasNotif, this.onRequest);
  final bool hasNotif;
  final VoidCallback onRequest;

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    return FlCard(
      padding: const EdgeInsets.all(16),
      child: Row(
        children: [
          Container(
            width: 40,
            height: 40,
            decoration: BoxDecoration(
              color:
                  (hasNotif ? AirClipTheme.lanGreen : AirClipTheme.offlineAmber)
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
                  hasNotif ? '可正常展示文件传输进度与接收完成提醒' : '建议授权以便显示大文件传输进度与接收提醒',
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
            FilledButton.tonal(onPressed: onRequest, child: const Text('授权')),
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
    required this.onRequestNotificationPermission,
    required this.onChangeThemeMode,
    required this.onChangeSeedColor,
  });

  final ValueListenable<_SettingsSnapshot> snapshot;
  final VoidCallback onRequestNotificationPermission;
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
      appBar: AppBar(title: const Text('通知与外观')),
      body: ListView(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 36),
        children: [
          const SectionHeader(title: '通知权限'),
          _NotificationCard(
            widget.snapshot.value.hasNotificationPermission,
            widget.onRequestNotificationPermission,
          ),
          const SizedBox(height: 20),
          const SectionHeader(title: '深浅外观'),
          ThemeModePicker(
            mode: _themeMode,
            onChanged: (next) {
              HapticFeedback.selectionClick();
              setState(() => _themeMode = next);
              widget.onChangeThemeMode(next);
            },
          ),
          const SizedBox(height: 20),
          const SectionHeader(title: '主题强调色'),
          FlCard(
            padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 18),
            child: GridView.builder(
              shrinkWrap: true,
              physics: const NeverScrollableScrollPhysics(),
              itemCount: AirClipTheme.accentPresets.length,
              gridDelegate: SliverGridDelegateWithFixedCrossAxisCount(
                crossAxisCount: 3,
                mainAxisSpacing: 16,
                crossAxisSpacing: 12,
                mainAxisExtent: 62 + MediaQuery.textScalerOf(context).scale(12) * 2,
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
