import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import 'models/airclip_models.dart';
import 'pages/dashboard_page.dart';
import 'pages/history_page.dart';
import 'pages/qr_scanner_page.dart';
import 'pages/settings_page.dart';
import 'services/native_bridge.dart';
import 'theme/airclip_theme.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(const AirClipApp());
}

class AirClipApp extends StatefulWidget {
  const AirClipApp({super.key});

  @override
  State<AirClipApp> createState() => _AirClipAppState();
}

class _AirClipAppState extends State<AirClipApp> with WidgetsBindingObserver {
  final GlobalKey<ScaffoldMessengerState> _messengerKey =
      GlobalKey<ScaffoldMessengerState>();
  final GlobalKey<NavigatorState> _navKey = GlobalKey<NavigatorState>();

  AirClipConfig _config = AirClipConfig.empty();
  List<DeviceInfo> _devices = const [];
  List<TransferRecord> _history = const [];
  ProbeSummary? _lastProbe;
  ReceiverState _receiverState = ReceiverState.stopped();
  bool _probing = false;
  bool _syncingClipboard = false;
  bool _hasNotifPerm = true;
  int _tabIndex = 0;

  StreamSubscription<Map<Object?, Object?>>? _eventSub;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _bootstrap();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _eventSub?.cancel();
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      unawaited(_onAppResumed());
    }
  }

  Future<void> _onAppResumed() async {
    await _reloadReceiverState();
    await _reloadHistoryAndDevices();
    if (_config.isConfigured && _config.autoSyncClipboardOnResume) {
      // Short delay so Android grants window focus before reading clipboard
      await Future<void>.delayed(const Duration(milliseconds: 350));
      if (!mounted) return;
      await _syncClipboard(silent: true, autoResume: true);
    }
  }

  Future<void> _bootstrap() async {
    try {
      final cfg = await NativeBridge.getConfig();
      final cached = await NativeBridge.getCachedDevices();
      final history = await NativeBridge.getHistory();
      final hasNotif = await NativeBridge.hasNotificationPermission();
      final rxState = await NativeBridge.getReceiverState();
      if (!mounted) return;
      setState(() {
        _config = cfg;
        _devices = cached;
        _history = history;
        _hasNotifPerm = hasNotif;
        _receiverState = rxState;
      });

      _eventSub = NativeBridge.events.listen((event) {
        final type = event['type'] as String?;
        if (type == 'history_updated') {
          _reloadHistoryAndDevices();
        } else if (type == 'receiver_state_changed') {
          final rawState = event['state'];
          if (rawState is Map<Object?, Object?> && mounted) {
            setState(() => _receiverState = ReceiverState.fromMap(rawState));
          } else {
            _reloadReceiverState();
          }
        } else if (type == 'pairing_uri') {
          final uri = event['uri'] as String?;
          if (uri != null && uri.isNotEmpty) {
            _applyPairingUri(uri);
          }
        }
      });

      final pendingUri = await NativeBridge.consumePendingPairingUri();
      if (pendingUri != null && pendingUri.isNotEmpty) {
        await _applyPairingUri(pendingUri);
      } else if (cfg.isConfigured) {
        unawaited(_probeAndRefresh(silent: true));
        if (cfg.autoSyncClipboardOnResume) {
          unawaited(Future<void>.delayed(const Duration(milliseconds: 450), () {
            if (mounted) _syncClipboard(silent: true, autoResume: true);
          }));
        }
      }
    } catch (_) {
      // Safe fallback for widget tests or non-Android hosts
    }
  }

  Future<void> _reloadReceiverState() async {
    try {
      final state = await NativeBridge.getReceiverState();
      if (!mounted) return;
      setState(() => _receiverState = state);
    } catch (_) {}
  }

  Future<void> _toggleLiveReceiver() async {
    if (!_config.isConfigured) {
      _showSnack('请先完成服务器配对配置');
      setState(() => _tabIndex = 2);
      return;
    }
    try {
      if (_receiverState.running) {
        final state = await NativeBridge.stopLiveReceiver();
        if (!mounted) return;
        setState(() => _receiverState = state);
        _showSnack('实时接收已关闭，恢复零后台功耗');
      } else {
        final state = await NativeBridge.startLiveReceiver();
        if (!mounted) return;
        setState(() => _receiverState = state);
        _showSnack('已开启实时接收模式');
      }
    } catch (e) {
      _showSnack('切换实时接收失败：$e');
    }
  }

  Future<void> _syncClipboard({
    bool silent = false,
    bool autoResume = false,
  }) async {
    if (_syncingClipboard) return;
    if (!_config.isConfigured) {
      if (!silent) {
        _showSnack('请先完成服务器配对配置');
        setState(() => _tabIndex = 2);
      }
      return;
    }
    if (!silent) {
      setState(() => _syncingClipboard = true);
    }
    try {
      String? clipText;
      try {
        final clip = await Clipboard.getData(Clipboard.kTextPlain);
        clipText = clip?.text;
      } catch (_) {}

      final res = await NativeBridge.syncClipboardNow(
        text: clipText,
        targetDeviceId: _effectiveTargetId(),
        autoResume: autoResume,
      );
      if (!mounted) return;
      await _reloadHistoryAndDevices();
      if (!silent) {
        _showSnack(res.message.isNotEmpty
            ? res.message
            : (res.ok ? '已同步剪贴板' : (res.error ?? '剪贴板同步失败')));
      } else if (res.pushed || res.pulledCount > 0) {
        _showSnack(res.message);
      }
    } catch (e) {
      if (!silent) _showSnack('同步剪贴板失败：$e');
    } finally {
      if (mounted && !silent) {
        setState(() => _syncingClipboard = false);
      }
    }
  }

  Future<void> _copyHistoryText(String text) async {
    await NativeBridge.copyToClipboard(text);
    _showSnack('已复制到剪贴板');
  }

  Future<void> _openHistoryUri(String uri, String kind) async {
    final mimeHint = switch (kind) {
      'image' => 'image/*',
      'video' => 'video/*',
      _ => null,
    };
    final res = await NativeBridge.openUri(uri, mimeType: mimeHint);
    if ((res['ok'] as bool?) != true) {
      _showSnack((res['error'] as String?) ?? '无法打开该文件');
    }
  }

  Future<void> _reloadHistoryAndDevices() async {
    try {
      final history = await NativeBridge.getHistory();
      final devices = await NativeBridge.getCachedDevices();
      if (!mounted) return;
      setState(() {
        _history = history;
        if (devices.isNotEmpty) _devices = devices;
      });
    } catch (_) {}
  }

  Future<void> _probeAndRefresh({bool silent = false}) async {
    if (_probing) return;
    if (!_config.isConfigured) {
      if (!silent) _showSnack('请先在「设置」中扫码或填入服务器与密钥');
      return;
    }
    setState(() => _probing = true);
    try {
      final summary = await NativeBridge.probeAndRefreshDevices();
      final refreshedCfg = await NativeBridge.getConfig();
      if (!mounted) return;
      setState(() {
        _config = refreshedCfg;
        _lastProbe = summary;
        _devices = summary.devices;
      });
      if (!silent) {
        final lanCount = summary.devices.where((d) => d.lanReachable).length;
        if (lanCount > 0) {
          _showSnack('局域网直连就绪 · 发现 $lanCount 台直连设备');
        } else if (summary.vpsReachable) {
          _showSnack(
              '公网连接正常 (${summary.vpsLatencyMs}ms) · 发现 ${summary.devices.length} 台设备');
        } else {
          _showSnack(summary.vpsError ?? '未检测到在线设备，请确认电脑端已启动');
        }
      }
    } catch (e) {
      if (!silent) _showSnack('连接探测失败：$e');
    } finally {
      if (mounted) setState(() => _probing = false);
    }
  }

  Future<void> _applyPairingUri(String rawUri) async {
    final res = await NativeBridge.parseAndApplyPairingUri(rawUri);
    if (!mounted) return;
    if (!res.ok) {
      _showSnack(res.error ?? '无效的配对链接');
      return;
    }
    setState(() {
      if (res.config != null) _config = res.config!;
      if (res.devices.isNotEmpty) _devices = res.devices;
    });
    final label = res.pairedTargetName.isNotEmpty
        ? '已配对 ${res.pairedTargetName}，正在探测连接...'
        : '配对配置已导入，正在探测连接...';
    _showSnack(label);
    await _probeAndRefresh(silent: false);
  }

  Future<void> _openQrScanner() async {
    final nav = _navKey.currentState;
    if (nav == null) return;
    final scanned = await nav.push<String>(
      MaterialPageRoute(builder: (_) => const QrScannerPage()),
    );
    if (!mounted || scanned == null || scanned.isEmpty) return;
    if (scanned == '__PASTE__') {
      await _openPastePairingDialog();
      return;
    }
    await _applyPairingUri(scanned);
  }

  Future<void> _openPastePairingDialog() async {
    final ctx = _navKey.currentContext;
    if (ctx == null) return;
    final ctrl = TextEditingController();
    final clip = await Clipboard.getData(Clipboard.kTextPlain);
    final clipText = clip?.text?.trim() ?? '';
    if (clipText.startsWith('airclip://pair')) {
      ctrl.text = clipText;
    }

    if (!ctx.mounted) return;
    final result = await showDialog<String>(
      context: ctx,
      builder: (dCtx) => AlertDialog(
        title: const Text('粘贴配对链接'),
        content: TextField(
          controller: ctrl,
          maxLines: 4,
          minLines: 2,
          autofocus: true,
          decoration: const InputDecoration(
            hintText: 'airclip://pair?url=...&token=...',
            helperText: '支持电脑端生成的完整配对 URI（含局域网指纹缓存）',
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(dCtx),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(dCtx, ctrl.text.trim()),
            child: const Text('导入配对'),
          ),
        ],
      ),
    );
    ctrl.dispose();
    if (result != null && result.isNotEmpty) {
      await _applyPairingUri(result);
    }
  }

  Future<void> _handleSendClipboardText() async {
    if (!_config.isConfigured) {
      _showSnack('请先完成服务器配对配置');
      setState(() => _tabIndex = 2);
      return;
    }
    final clip = await Clipboard.getData(Clipboard.kTextPlain);
    final clipText = clip?.text ?? '';
    if (clipText.trim().isNotEmpty) {
      await NativeBridge.sendText(
        clipText,
        targetDeviceId: _effectiveTargetId(),
        syncSource: 'clipboard',
      );
      _showSnack('已提交剪贴板文本至原生流式传输服务');
      return;
    }

    // If clipboard is empty, open quick text input dialog
    final ctx = _navKey.currentContext;
    if (ctx == null || !ctx.mounted) return;
    final ctrl = TextEditingController();
    final typed = await showDialog<String>(
      context: ctx,
      builder: (dCtx) => AlertDialog(
        title: const Text('发送文本到电脑剪贴板'),
        content: TextField(
          controller: ctrl,
          maxLines: 5,
          minLines: 2,
          autofocus: true,
          decoration: const InputDecoration(
            hintText: '系统剪贴板为空，可在此输入要发送的文本...',
          ),
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(dCtx),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(dCtx, ctrl.text),
            child: const Text('发送'),
          ),
        ],
      ),
    );
    ctrl.dispose();
    if (typed != null && typed.trim().isNotEmpty) {
      await NativeBridge.sendText(
        typed,
        targetDeviceId: _effectiveTargetId(),
      );
      _showSnack('已提交文本至原生流式传输服务');
    }
  }

  Future<void> _handlePickMedia() async {
    if (!_config.isConfigured) {
      _showSnack('请先完成服务器配对配置');
      setState(() => _tabIndex = 2);
      return;
    }
    final res = await NativeBridge.pickMediaAndSend(
      targetDeviceId: _effectiveTargetId(),
    );
    if ((res['ok'] as bool?) == true) {
      final count = (res['count'] as num?)?.toInt() ?? 1;
      _showSnack('已提交 $count 个媒体文件至原生流式传输服务');
    }
  }

  Future<void> _handlePickFiles() async {
    if (!_config.isConfigured) {
      _showSnack('请先完成服务器配对配置');
      setState(() => _tabIndex = 2);
      return;
    }
    final res = await NativeBridge.pickFilesAndSend(
      targetDeviceId: _effectiveTargetId(),
    );
    if ((res['ok'] as bool?) == true) {
      final count = (res['count'] as num?)?.toInt() ?? 1;
      _showSnack('已提交 $count 个文件至原生流式传输服务');
    }
  }

  String? _effectiveTargetId() {
    if (_config.defaultTargetId.isNotEmpty) return _config.defaultTargetId;
    if (_devices.isNotEmpty) return _devices.first.deviceId;
    return null;
  }

  Future<void> _selectDefaultTarget(DeviceInfo device) async {
    final updated = await NativeBridge.saveConfig({
      'default_target_id': device.deviceId,
    });
    if (!mounted) return;
    setState(() => _config = updated);
    _showSnack('已将「${device.name}」设为默认接收目标');
  }

  Future<void> _toggleAskWhenMultiple(bool value) async {
    final updated = await NativeBridge.saveConfig({
      'ask_when_multiple': value,
    });
    if (!mounted) return;
    setState(() => _config = updated);
  }

  Future<void> _saveServerSettings({
    required String serverUrl,
    required String token,
    required String deviceName,
    required String manualLanAddr,
  }) async {
    final updated = await NativeBridge.saveConfig({
      'server_url': serverUrl,
      'token': token,
      'device_name': deviceName,
      'manual_lan_addr': manualLanAddr,
    });
    if (!mounted) return;
    setState(() => _config = updated);
    _showSnack('配置已保存，正在探测连接...');
    await _probeAndRefresh(silent: false);
  }

  Future<void> _changeThemeMode(ThemeMode mode) async {
    final updated = await NativeBridge.saveConfig({
      'theme_mode': AirClipConfig.themeModeToWire(mode),
    });
    if (!mounted) return;
    setState(() => _config = updated);
  }

  Future<void> _changeSeedColor(Color color) async {
    final updated = await NativeBridge.saveConfig({
      'seed_color': color.toARGB32(),
    });
    if (!mounted) return;
    setState(() => _config = updated);
  }

  Future<void> _toggleAutoSyncClipboardOnResume(bool enabled) async {
    final updated = await NativeBridge.saveConfig({
      'auto_sync_clipboard_on_resume': enabled,
    });
    if (!mounted) return;
    setState(() => _config = updated);
  }

  Future<void> _changeReceiverAutoSleepMinutes(int minutes) async {
    final updated = await NativeBridge.saveConfig({
      'receiver_auto_sleep_minutes': minutes,
    });
    if (!mounted) return;
    setState(() => _config = updated);
    if (_receiverState.running) {
      // Restart or refresh running receiver timer
      await NativeBridge.startLiveReceiver();
    }
  }

  Future<void> _toggleExcludeFromRecents(bool enabled) async {
    await NativeBridge.setExcludeFromRecents(enabled);
    if (!mounted) return;
    setState(() {
      _config = _config.copyWith(excludeFromRecents: enabled);
    });
    _showSnack(enabled ? '已启用隐藏后台任务' : '已恢复在最近任务中显示');
  }

  Future<void> _changeLanTimeout(int timeoutMs) async {
    final updated = await NativeBridge.saveConfig({
      'lan_probe_timeout_ms': timeoutMs,
    });
    if (!mounted) return;
    setState(() => _config = updated);
  }

  Future<void> _requestNotificationPermission() async {
    final granted = await NativeBridge.requestNotificationPermission();
    if (!mounted) return;
    setState(() => _hasNotifPerm = granted);
    _showSnack(granted ? '通知权限已授予' : '未授予通知权限，可在系统设置中开启');
  }

  Future<void> _clearHistory() async {
    await NativeBridge.clearHistory();
    if (!mounted) return;
    setState(() => _history = const []);
    _showSnack('传输记录已清空');
  }

  void _showSnack(String message) {
    final messenger = _messengerKey.currentState;
    if (messenger == null) return;
    messenger.hideCurrentSnackBar();
    messenger.showSnackBar(
      SnackBar(
        content: Text(message),
        duration: const Duration(milliseconds: 2400),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final seed = _config.seedColor;
    return MaterialApp(
      title: 'AirClip',
      debugShowCheckedModeBanner: false,
      navigatorKey: _navKey,
      scaffoldMessengerKey: _messengerKey,
      themeMode: _config.themeMode,
      theme: AirClipTheme.build(seed, Brightness.light),
      darkTheme: AirClipTheme.build(seed, Brightness.dark),
      home: Builder(
        builder: (context) {
          final isDark = Theme.of(context).brightness == Brightness.dark;
          final scheme = Theme.of(context).colorScheme;
          return AnnotatedRegion<SystemUiOverlayStyle>(
            value: SystemUiOverlayStyle(
              statusBarColor: Colors.transparent,
              statusBarIconBrightness:
                  isDark ? Brightness.light : Brightness.dark,
              systemNavigationBarColor: scheme.surfaceContainerLow,
              systemNavigationBarIconBrightness:
                  isDark ? Brightness.light : Brightness.dark,
            ),
            child: Scaffold(
              body: SafeArea(
                bottom: false,
                child: IndexedStack(
                  index: _tabIndex,
                  children: [
                    DashboardPage(
                      config: _config,
                      devices: _devices,
                      lastProbe: _lastProbe,
                      probing: _probing,
                      receiverState: _receiverState,
                      syncingClipboard: _syncingClipboard,
                      onProbe: () => _probeAndRefresh(silent: false),
                      onToggleLiveReceiver: _toggleLiveReceiver,
                      onSyncClipboard: () =>
                          _syncClipboard(silent: false, autoResume: false),
                      onSelectDefaultTarget: _selectDefaultTarget,
                      onToggleAskWhenMultiple: _toggleAskWhenMultiple,
                      onSendClipboardText: _handleSendClipboardText,
                      onPickMedia: _handlePickMedia,
                      onPickFiles: _handlePickFiles,
                      onOpenPairing: _openQrScanner,
                      lastRecord: _history.isNotEmpty ? _history.first : null,
                    ),
                    HistoryPage(
                      records: _history,
                      onRefresh: _reloadHistoryAndDevices,
                      onClear: _clearHistory,
                      onCopyText: _copyHistoryText,
                      onOpenUri: _openHistoryUri,
                    ),
                    SettingsPage(
                      config: _config,
                      hasNotificationPermission: _hasNotifPerm,
                      onSaveServerSettings: _saveServerSettings,
                      onScanQr: _openQrScanner,
                      onPastePairingUri: _openPastePairingDialog,
                      onChangeThemeMode: _changeThemeMode,
                      onChangeSeedColor: _changeSeedColor,
                      onToggleAutoSyncClipboardOnResume:
                          _toggleAutoSyncClipboardOnResume,
                      onChangeReceiverAutoSleepMinutes:
                          _changeReceiverAutoSleepMinutes,
                      onToggleExcludeFromRecents: _toggleExcludeFromRecents,
                      onChangeLanTimeout: _changeLanTimeout,
                      onRequestNotificationPermission:
                          _requestNotificationPermission,
                    ),
                  ],
                ),
              ),
              bottomNavigationBar: NavigationBar(
                selectedIndex: _tabIndex,
                onDestinationSelected: (idx) {
                  setState(() => _tabIndex = idx);
                  if (idx == 1) {
                    _reloadHistoryAndDevices();
                  }
                },
                destinations: const [
                  NavigationDestination(
                    icon: Icon(Icons.space_dashboard_outlined),
                    selectedIcon: Icon(Icons.space_dashboard_rounded),
                    label: '仪表盘',
                  ),
                  NavigationDestination(
                    icon: Icon(Icons.history_outlined),
                    selectedIcon: Icon(Icons.history_rounded),
                    label: '传输记录',
                  ),
                  NavigationDestination(
                    icon: Icon(Icons.tune_outlined),
                    selectedIcon: Icon(Icons.tune_rounded),
                    label: '设置',
                  ),
                ],
              ),
            ),
          );
        },
      ),
    );
  }
}
