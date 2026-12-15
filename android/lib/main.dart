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
  ServerBufferConfig? _serverBufferConfig;
  bool _probing = false;
  bool _pullingClipboard = false;
  bool _pushingClipboard = false;
  bool _savingServerBuffer = false;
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
    await _reloadConfigAndReceiverState();
    await _reloadHistoryAndDevices();
    if (_config.isConfigured && !_config.isPureLanMode) {
      // Auto-drain any offline inbox items seamlessly when returning to app
      unawaited(_pullPendingQuietly());
    }
  }

  Future<void> _pullPendingQuietly() async {
    try {
      final res = await NativeBridge.pullPendingItems();
      final count = (res['pulled_count'] as num?)?.toInt() ?? 0;
      if (count > 0 && mounted) {
        await _reloadHistoryAndDevices();
        _showSnack('已自动接收 $count 项暂存内容');
      }
    } catch (_) {}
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
        if (!cfg.isPureLanMode) {
          unawaited(_loadServerBufferConfig());
          unawaited(_pullPendingQuietly());
        }
      }
    } catch (_) {
      // Safe fallback for widget tests or non-Android hosts
    }
  }

  Future<void> _loadServerBufferConfig() async {
    if (_config.isPureLanMode || !_config.isConfigured) return;
    try {
      final res = await NativeBridge.getServerConfig();
      if (!mounted) return;
      if (res.ok) {
        setState(() => _serverBufferConfig = res);
      }
    } catch (_) {}
  }

  Future<void> _saveVpsBufferMb(int maxOfflineMb) async {
    setState(() => _savingServerBuffer = true);
    try {
      final res = await NativeBridge.updateServerConfig(maxOfflineMb);
      if (!mounted) return;
      if (res.ok) {
        setState(() => _serverBufferConfig = res);
        _showSnack('已将 VPS 离线缓冲上限更新为 ${res.maxOfflineMb} MB');
      } else {
        _showSnack(res.error ?? '更新 VPS 缓冲失败');
      }
    } catch (e) {
      _showSnack('更新 VPS 缓冲失败：$e');
    } finally {
      if (mounted) setState(() => _savingServerBuffer = false);
    }
  }

  Future<void> _reloadConfigAndReceiverState() async {
    try {
      final cfg = await NativeBridge.getConfig();
      final state = await NativeBridge.getReceiverState();
      if (!mounted) return;
      setState(() {
        _config = cfg;
        _receiverState = state;
      });
    } catch (_) {}
  }

  Future<void> _handlePullClipboardFromPc() async {
    if (_pullingClipboard) return;
    if (!_config.isConfigured) {
      _showSnack('请先完成扫码配对');
      setState(() => _tabIndex = 2);
      return;
    }
    setState(() => _pullingClipboard = true);
    try {
      final res = await NativeBridge.pullClipboardFromPc(
        targetDeviceId: _effectiveTargetId(),
      );
      if (!mounted) return;
      await _reloadHistoryAndDevices();
      if (res.ok && res.kind == 'image' && res.savedUri != null) {
        _showSnackWithAction(
          res.message.isNotEmpty ? res.message : '已保存电脑截图到相册',
          actionLabel: '查看',
          onAction: () => _openHistoryUri(res.savedUri!, 'image'),
        );
      } else {
        _showSnack(
          res.message.isNotEmpty
              ? res.message
              : (res.error ?? '获取电脑剪贴板失败'),
        );
      }
    } catch (e) {
      _showSnack('获取电脑剪贴板失败：$e');
    } finally {
      if (mounted) setState(() => _pullingClipboard = false);
    }
  }

  Future<void> _handlePushClipboardToPc() async {
    if (_pushingClipboard) return;
    if (!_config.isConfigured) {
      _showSnack('请先完成扫码配对');
      setState(() => _tabIndex = 2);
      return;
    }
    setState(() => _pushingClipboard = true);
    try {
      String? clipText;
      try {
        final clip = await Clipboard.getData(Clipboard.kTextPlain);
        clipText = clip?.text;
      } catch (_) {}

      final res = await NativeBridge.pushClipboardToPc(
        text: clipText,
        targetDeviceId: _effectiveTargetId(),
      );
      if (!mounted) return;
      await _reloadHistoryAndDevices();
      _showSnack(
        res.message.isNotEmpty
            ? res.message
            : (res.error ?? '发送手机剪贴板失败'),
      );
    } catch (e) {
      _showSnack('发送手机剪贴板失败：$e');
    } finally {
      if (mounted) setState(() => _pushingClipboard = false);
    }
  }

  Future<void> _handlePinShortcut(String mode) async {
    try {
      final res = await NativeBridge.pinClipboardShortcut(mode);
      if (!mounted) return;
      if ((res['ok'] as bool?) == true) {
        final label = (res['label'] as String?) ?? '快捷方式';
        _showSnack('已请求添加「$label」到手机桌面');
      } else {
        _showSnack((res['error'] as String?) ?? '请长按桌面 AirClip 图标使用快捷方式');
      }
    } catch (e) {
      _showSnack('添加快捷方式失败：$e');
    }
  }

  Future<void> _showPinShortcutSheet() async {
    final ctx = _navKey.currentContext;
    if (ctx == null || !ctx.mounted) return;
    await showModalBottomSheet<void>(
      context: ctx,
      showDragHandle: true,
      builder: (sheetCtx) => SafeArea(
        child: Padding(
          padding: const EdgeInsets.fromLTRB(20, 4, 20, 20),
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              const Text(
                '添加桌面快捷方式',
                style: TextStyle(fontSize: 17, fontWeight: FontWeight.w700),
              ),
              const SizedBox(height: 6),
              Text(
                '放在手机桌面一点即用，零后台耗电；也可长按桌面 AirClip 图标直接触发。',
                style: TextStyle(
                  fontSize: 12.5,
                  color: Theme.of(sheetCtx).colorScheme.onSurfaceVariant,
                ),
              ),
              const SizedBox(height: 14),
              ListTile(
                leading: const Icon(Icons.download_rounded),
                title: const Text('取电脑剪贴板'),
                subtitle: const Text('拉取电脑最新文本或截图到手机'),
                shape: RoundedRectangleBorder(
                  borderRadius: BorderRadius.circular(14),
                ),
                onTap: () {
                  Navigator.pop(sheetCtx);
                  _handlePinShortcut('pull');
                },
              ),
              const SizedBox(height: 6),
              ListTile(
                leading: const Icon(Icons.upload_rounded),
                title: const Text('发手机剪贴板'),
                subtitle: const Text('将手机最新剪贴板发送到电脑'),
                shape: RoundedRectangleBorder(
                  borderRadius: BorderRadius.circular(14),
                ),
                onTap: () {
                  Navigator.pop(sheetCtx);
                  _handlePinShortcut('push');
                },
              ),
            ],
          ),
        ),
      ),
    );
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
      if (!silent) _showSnack('请先在「设置」中扫码或填入配置');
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
          _showSnack('局域网直连就绪 · 发现 $lanCount 台设备');
        } else if (summary.vpsReachable) {
          _showSnack(
            '公网连接正常 (${summary.vpsLatencyMs}ms) · 发现 ${summary.devices.length} 台设备',
          );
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
    if (!_config.isPureLanMode) {
      unawaited(_loadServerBufferConfig());
    }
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

  Future<void> _handlePickMedia() async {
    if (!_config.isConfigured) {
      _showSnack('请先完成扫码配对');
      setState(() => _tabIndex = 2);
      return;
    }
    final res = await NativeBridge.pickMediaAndSend(
      targetDeviceId: _effectiveTargetId(),
    );
    if ((res['ok'] as bool?) == true) {
      final count = (res['count'] as num?)?.toInt() ?? 1;
      _showSnack('已提交 $count 个媒体文件发送');
    }
  }

  Future<void> _handlePickFiles() async {
    if (!_config.isConfigured) {
      _showSnack('请先完成扫码配对');
      setState(() => _tabIndex = 2);
      return;
    }
    final res = await NativeBridge.pickFilesAndSend(
      targetDeviceId: _effectiveTargetId(),
    );
    if ((res['ok'] as bool?) == true) {
      final count = (res['count'] as num?)?.toInt() ?? 1;
      _showSnack('已提交 $count 个文件发送');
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
    _showSnack('默认目标已切换为「${device.name}」');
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
    if (!updated.isPureLanMode) {
      unawaited(_loadServerBufferConfig());
    }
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

  Future<void> _toggleExcludeFromRecents(bool enabled) async {
    await NativeBridge.setExcludeFromRecents(enabled);
    if (!mounted) return;
    setState(() {
      _config = _config.copyWith(excludeFromRecents: enabled);
    });
    _showSnack(enabled ? '已从最近任务列表隐藏' : '已恢复在最近任务中显示');
  }

  Future<void> _changeLanTimeout(int timeoutMs) async {
    final updated = await NativeBridge.saveConfig({
      'lan_probe_timeout_ms': timeoutMs,
    });
    if (!mounted) return;
    setState(() => _config = updated);
  }

  Future<void> _changeRelayMaxThreads(int threads) async {
    final clamped = threads.clamp(1, 12);
    final updated = await NativeBridge.saveConfig({
      'relay_max_threads': clamped,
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

  void _showSnackWithAction(
    String message, {
    required String actionLabel,
    required VoidCallback onAction,
  }) {
    final messenger = _messengerKey.currentState;
    if (messenger == null) return;
    messenger.hideCurrentSnackBar();
    messenger.showSnackBar(
      SnackBar(
        content: Text(message),
        duration: const Duration(milliseconds: 3500),
        action: SnackBarAction(label: actionLabel, onPressed: onAction),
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
                      pullingClipboard: _pullingClipboard,
                      pushingClipboard: _pushingClipboard,
                      onProbe: () => _probeAndRefresh(silent: false),
                      onPullClipboardFromPc: _handlePullClipboardFromPc,
                      onPushClipboardToPc: _handlePushClipboardToPc,
                      onPinShortcutMenu: _showPinShortcutSheet,
                      onSelectDefaultTarget: _selectDefaultTarget,
                      onPickMedia: _handlePickMedia,
                      onPickFiles: _handlePickFiles,
                      onOpenPairing: _openQrScanner,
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
                      serverBufferConfig: _serverBufferConfig,
                      savingServerBuffer: _savingServerBuffer,
                      onSaveServerSettings: _saveServerSettings,
                      onSaveVpsBufferMb: _saveVpsBufferMb,
                      onScanQr: _openQrScanner,
                      onPastePairingUri: _openPastePairingDialog,
                      onPinShortcut: _handlePinShortcut,
                      onChangeThemeMode: _changeThemeMode,
                      onChangeSeedColor: _changeSeedColor,
                      onToggleAskWhenMultiple: _toggleAskWhenMultiple,
                      onToggleExcludeFromRecents: _toggleExcludeFromRecents,
                      onChangeLanTimeout: _changeLanTimeout,
                      onChangeRelayMaxThreads: _changeRelayMaxThreads,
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
                  if (idx == 1) _reloadHistoryAndDevices();
                  if (idx == 2 && !_config.isPureLanMode) {
                    _loadServerBufferConfig();
                  }
                },
                destinations: const [
                  NavigationDestination(
                    icon: Icon(Icons.home_outlined),
                    selectedIcon: Icon(Icons.home_rounded),
                    label: '首页',
                  ),
                  NavigationDestination(
                    icon: Icon(Icons.history_outlined),
                    selectedIcon: Icon(Icons.history_rounded),
                    label: '记录',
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
