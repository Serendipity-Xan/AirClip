import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import 'models/airclip_models.dart';
import 'pages/dashboard_page.dart';
import 'pages/history_page.dart';
import 'pages/media_picker_page.dart';
import 'pages/qr_scanner_page.dart';
import 'pages/settings_page.dart';
import 'services/native_bridge.dart';
import 'theme/airclip_page_route.dart';
import 'theme/airclip_theme.dart';
import 'widgets/fl_capsule_nav.dart';
import 'widgets/lan_outbox_panel.dart';
import 'widgets/route_panel.dart';
import 'widgets/target_picker.dart';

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
  final _settingsKey = GlobalKey<SettingsPageState>();

  void _resetRoutes() {
    RoutePanel.resetForGroup(loading: _config.isConfigured);
    if (_config.isConfigured) unawaited(RoutePanel.sync());
  }

  AirClipConfig _config = AirClipConfig.empty();
  List<DeviceInfo> _devices = const [];
  int _deviceRevision = 0;
  List<TransferRecord> _history = const [];
  int _historyGeneration = 0;
  ProbeSummary? _lastProbe;
  Timer? _probeExpiry;
  bool _disconnected = false;

  void _onRouteState() {
    final disconnected = RoutePanel.state.value['disconnect'] == true;
    if (_disconnected == disconnected) return;
    _disconnected = disconnected;
    if (mounted) setState(() => _lastProbe = null);
  }

  void _setReceiverState(ReceiverState next) {
    if (_receiverState.wsConnected && !next.wsConnected) _lastProbe = null;
    _receiverState = next;
  }
  ReceiverState _receiverState = ReceiverState.stopped();
  ServerBufferConfig? _serverBufferConfig;
  int? _probingRevision;
  bool get _probing => _probingRevision == _deviceRevision;
  bool _pullingClipboard = false;
  bool _awaitingPullConsent = false;
  bool _pushingClipboard = false;
  bool _savingServerBuffer = false;
  bool _hasNotifPerm = true;
  bool? _overlayAllowed;
  int _permissionRead = 0;

  Future<void> _refreshPermissions({bool initial = false}) async {
    final read = ++_permissionRead;
    bool? allowed;
    try {
      allowed = await NativeBridge.canDrawOverlays();
    } catch (_) {
      // A missing platform response does not establish permission.
    }
    if (!mounted || read != _permissionRead) return;
    if (allowed != _overlayAllowed) setState(() => _overlayAllowed = allowed);
    if (initial) return; // Notification permission is included in bootstrap.
    try {
      final granted = await NativeBridge.hasNotificationPermission();
      if (mounted && read == _permissionRead && granted != _hasNotifPerm) {
        setState(() => _hasNotifPerm = granted);
      }
    } catch (_) {}
  }
  int _tabIndex = 0;
  String? _pendingInstallUri;
  String? _pendingInstallFilename;
  bool _installDialogOpen = false;
  final _outbox = GlobalKey<LanOutboxPanelState>();
  int _batches = 0;
  Timer? _monitor, _hideNotice;
  OverlayEntry? _notice;
  bool _counting = false;
  void _watch() {
    _monitor?.cancel();
    _monitor = Timer.periodic(const Duration(seconds: 1), (t) {
      _countBatches();
      if (t.tick % 6 == 0 && _config.isConfigured) RoutePanel.sync();
    });
    _countBatches();
  }

  Future<void> _countBatches() async {
    if (_counting || !mounted) return;
    _counting = true;
    try {
      final tasks =
          await const MethodChannel(
            'com.airclip/native',
          ).invokeListMethod<Map<Object?, Object?>>('transferTasks') ??
          [];
      if (!mounted) return;
      final count = tasks
          .where((r) => r['state'] != 'done')
          .map((r) => r['batch'])
          .toSet()
          .length;
      if (count < _batches) _outbox.currentState?.refresh();
      if (count != _batches) setState(() => _batches = count);
    } on MissingPluginException {
      // No native bridge during widget tests.
    } on PlatformException {
      // Retry on the next foreground tick.
    } finally {
      _counting = false;
    }
  }

  DateTime? _lastBootstrapAt;

  StreamSubscription<Map<Object?, Object?>>? _eventSub;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    RoutePanel.state.addListener(_onRouteState);
    _disconnected = RoutePanel.state.value['disconnect'] == true;
    _bootstrap();
    unawaited(_refreshPermissions(initial: true));
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) unawaited(_checkShortcut());
    });
    _watch();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    RoutePanel.state.removeListener(_onRouteState);
    _probeExpiry?.cancel();
    unawaited(_discardPullConsent());
    _monitor?.cancel();
    _hideNotice?.cancel();
    _notice?.remove();
    _shortcutTimer?.cancel();
    _eventSub?.cancel();
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      _watch();
      _outbox.currentState?.refresh();
      unawaited(_refreshPermissions());
      unawaited(_onAppResumed());
      unawaited(_checkShortcut());
    } else {
      _shortcutTimer?.cancel();
      _monitor?.cancel();
    }
  }

  Future<void> _onAppResumed() async {
    final bootAt = _lastBootstrapAt;
    if (bootAt != null &&
        DateTime.now().difference(bootAt) < const Duration(milliseconds: 900)) {
      return;
    }
    try {
      final revision = _deviceRevision;
      final historyGeneration = _historyGeneration;
      final results = await Future.wait<Object?>([
        NativeBridge.getConfig(),
        NativeBridge.getReceiverState(),
        NativeBridge.getHistory(),
        NativeBridge.getCachedDevices(),
        NativeBridge.getActiveTransferProgress(),
      ]);
      if (!mounted || revision != _deviceRevision) return;
      final cfg = results[0] as AirClipConfig;
      final rxState = results[1] as ReceiverState;
      final history = results[2] as List<TransferRecord>;
      final devices = results[3] as List<DeviceInfo>;
      final activeProgress = results[4] as TransferProgress?;

      final routesChanged = cfg.deviceId != _config.deviceId || cfg.token != _config.token ||
          cfg.serverUrl != _config.serverUrl || cfg.connectionEpoch != _config.connectionEpoch;
      final changed =
          cfg != _config ||
          rxState != _receiverState ||
          history.length != _history.length ||
          (history.isNotEmpty &&
              _history.isNotEmpty &&
              (history.first.id != _history.first.id ||
                  history.first.historyId != _history.first.historyId)) ||
          devices.length != _devices.length ||
          devices.asMap().entries.any(
            (e) =>
                e.value.deviceId != _devices[e.key].deviceId ||
                e.value.name != _devices[e.key].name ||
                !e.value.samePullIdentity(_devices[e.key]) ||
                e.value.defaultPullSource != _devices[e.key].defaultPullSource ||
                e.value.pullBlocked != _devices[e.key].pullBlocked ||
                e.value.canDefaultPull != _devices[e.key].canDefaultPull ||
                e.value.platform != _devices[e.key].platform ||
                e.value.online != _devices[e.key].online ||
                e.value.publicOnline != _devices[e.key].publicOnline ||
                e.value.lanReachable != _devices[e.key].lanReachable ||
                e.value.lanProbeFailed != _devices[e.key].lanProbeFailed ||
                e.value.clipboardPullSupported !=
                    _devices[e.key].clipboardPullSupported ||
                e.value.bestLanAddr != _devices[e.key].bestLanAddr ||
                e.value.lanLatencyMs != _devices[e.key].lanLatencyMs,
          );

      if (changed) {
        setState(() {
          if (routesChanged) {
            _deviceRevision++;
            _confirmedPeer = null;
            _lastProbe = null;
            _serverBufferConfig = null;
          }
          _config = cfg;
          _setReceiverState(rxState);
          if (historyGeneration == _historyGeneration) _history = history;
          _devices = devices;
        });
      }
      if (routesChanged) {
        _resetRoutes();
      } else if (cfg.isConfigured) {
        unawaited(RoutePanel.sync());
      }
      if (activeProgress != null) {
        _applyTransferProgress(activeProgress);
      }
    } catch (_) {}

    await _resumePendingApkInstallIfGranted();
    if (_config.isConfigured && _config.effectiveVpsEnabled) {
      // Auto-drain any offline inbox items seamlessly when returning to app
      unawaited(_pullPendingQuietly());
    }
  }

  void _applyTransferProgress(TransferProgress progress) {
    if (!progress.active || _batches == 0) _countBatches();
  }

  Future<void> _resumePendingApkInstallIfGranted() async {
    final uri = _pendingInstallUri;
    if (uri == null || uri.isEmpty) return;
    final filename = _pendingInstallFilename ?? '';
    try {
      final granted = await NativeBridge.canRequestPackageInstalls();
      if (!granted || !mounted) return;
      _pendingInstallUri = null;
      _pendingInstallFilename = null;
      final res = await NativeBridge.openUri(
        uri,
        mimeType: 'application/vnd.android.package-archive',
        filename: filename,
      );
      if ((res['ok'] as bool?) != true && mounted) {
        _showSnack((res['error'] as String?) ?? '无法拉起系统安装器');
      }
    } catch (_) {}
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
      _lastBootstrapAt = DateTime.now();
      final historyGeneration = _historyGeneration;
      final boot = await NativeBridge.getBootstrapState();
      if (!mounted || boot == null) return;

      final cfg = boot.config;
      setState(() {
        _config = cfg;
        _devices = boot.devices;
        if (historyGeneration == _historyGeneration) _history = boot.history;
        _hasNotifPerm = boot.hasNotificationPermission;
        _receiverState = boot.receiverState;
      });

      _resetRoutes();
      if (boot.activeTransferProgress != null) {
        _applyTransferProgress(boot.activeTransferProgress!);
      }

      _eventSub = NativeBridge.events.listen((event) {
        final type = event['type'] as String?;
        if (type == 'history_updated') {
          _outbox.currentState?.refresh();
          _reloadHistoryAndDevices();
        } else if (type == 'receiver_state_changed') {
          final rawState = event['state'];
          if (rawState is Map<Object?, Object?> && mounted) {
            final nextState = ReceiverState.fromMap(rawState);
            if (nextState != _receiverState) {
              setState(() => _setReceiverState(nextState));
            }
          }
        } else if (type == 'pairing_uri') {
          final uri = event['uri'] as String?;
          if (uri != null && uri.isNotEmpty) {
            _applyPairingUri(uri);
          }
        } else if (type == 'open_apk_needs_permission') {
          final uri = event['uri'] as String?;
          final filename = (event['filename'] as String?) ?? '安装包.apk';
          if (uri != null && uri.isNotEmpty) {
            unawaited(_showInstallPermissionDialog(uri, filename));
          }
        } else if (type == 'transfer_progress') {
          final raw = event['progress'];
          if (raw is Map<Object?, Object?> && mounted) {
            _applyTransferProgress(TransferProgress.fromMap(raw));
          }
        }
      });

      final pendingInstall = boot.pendingInstallPrompt;
      if (pendingInstall != null) {
        final uri = pendingInstall['uri'] as String?;
        final filename = (pendingInstall['filename'] as String?) ?? '安装包.apk';
        if (uri != null && uri.isNotEmpty) {
          WidgetsBinding.instance.addPostFrameCallback((_) {
            if (mounted) unawaited(_showInstallPermissionDialog(uri, filename));
          });
        }
      }

      final pendingUri = boot.pendingPairingUri;
      if (pendingUri != null && pendingUri.isNotEmpty) {
        await _applyPairingUri(pendingUri);
      } else if (cfg.isConfigured) {
        // Defer background network probes until after first frame paints so startup stays silky smooth
        WidgetsBinding.instance.addPostFrameCallback((_) {
          if (!mounted) return;
          unawaited(_probeAndRefresh(silent: true));
          if (!cfg.isPureLanMode) {
            unawaited(_loadServerBufferConfig());
            unawaited(_pullPendingQuietly());
          }
        });
      }
    } catch (_) {
      // Safe fallback for widget tests or non-Android hosts
    }
  }

  Future<void> _loadServerBufferConfig() async {
    if (_config.isPureLanMode || !_config.isConfigured) return;
    final cfg = _config;
    try {
      final res = await NativeBridge.getServerConfig();
      if (!mounted || _config.token != cfg.token || _config.serverUrl != cfg.serverUrl) return;
      if (res.ok && res != _serverBufferConfig) {
        setState(() => _serverBufferConfig = res);
      }
    } catch (_) {}
  }

  Future<void> _saveVpsBufferMb(int maxOfflineMb, int ttl) async {
    final cfg = _config;
    setState(() => _savingServerBuffer = true);
    try {
      final res = await NativeBridge.updateServerConfig(maxOfflineMb, ttl);
      if (!mounted || _config.token != cfg.token || _config.serverUrl != cfg.serverUrl) return;
      if (res.ok) {
        setState(() => _serverBufferConfig = res);
        _showSnack(
          ttl != 0 && res.ttlSeconds != ttl
              ? '服务器尚未应用新期限，请检查版本'
              : '已更新暂存上限和保留时间',
        );
      } else {
        _showSnack(res.error ?? '更新 VPS 缓冲失败');
      }
    } catch (e) {
      _showSnack('更新 VPS 缓冲失败：$e');
    } finally {
      if (mounted) setState(() => _savingServerBuffer = false);
    }
  }

  (String, String, String, String, String)? _confirmedPeer;

  (String, String, String, String, String) _confirmationKey(
    AirClipConfig cfg,
    DeviceInfo peer,
  ) =>
      (cfg.deviceId, cfg.token, cfg.serverUrl, peer.deviceId, peer.lanCertFp);

  bool _needsConfirmation(AirClipConfig cfg, List<DeviceInfo> peers) =>
      (cfg.needsTargetSelection ||
          (cfg.defaultTargetId.isNotEmpty && cfg.defaultTargetId != cfg.deviceId &&
              !peers.any((d) => d.deviceId == cfg.defaultTargetId))) &&
      (peers.length != 1 || _confirmedPeer != _confirmationKey(cfg, peers.single));

  bool _validPeer(AirClipConfig cfg, DeviceInfo peer, int revision) {
    if (!mounted) return false;
    if (revision == _deviceRevision && cfg.deviceId == _config.deviceId &&
        cfg.token == _config.token && cfg.serverUrl == _config.serverUrl &&
        _devices.any((d) => d.deviceId == peer.deviceId &&
            d.lanCertFp == peer.lanCertFp)) {
      return true;
    }
    _showSnack('设备或配对信息已变化，请重新选择');
    return false;
  }

  Future<void> _withTarget(
    String title,
    Future<void> Function(DeviceInfo peer, bool Function() valid) action,
  ) async {
    final ctx = _navKey.currentContext;
    if (ctx == null) return;
    final cfg = _config;
    final revision = _deviceRevision;
    final peers = targetPeers(cfg, _devices);
    if (!cfg.isConfigured || peers.isEmpty) {
      _showSnack(cfg.isConfigured ? '暂无设备，请探测设备或重新配对' : '请先完成扫码配对');
      return;
    }
    final confirm = _needsConfirmation(cfg, peers);
    final DeviceInfo peer;
    if (peers.length == 1 && !confirm) {
      peer = peers.single;
    } else {
      final id = await showTargetPicker(
        ctx,
        peers: peers,
        pinnedId: cfg.defaultTargetId,
        title: title,
      );
      if (id == null || !mounted) return;
      peer = peers.singleWhere((d) => d.deviceId == id);
    }
    bool valid() => _validPeer(cfg, peer, revision);

    if (!valid()) return;
    // A one-off confirmation is not a pin. Never save a hand-picked ID.
    if (confirm) setState(() => _confirmedPeer = _confirmationKey(cfg, peer));
    await action(peer, valid);
  }

  bool _selectingPull = false;

  Future<void> _startPull({bool choose = false, DeviceInfo? explicit}) async {
    final ctx = _navKey.currentContext;
    if (_selectingPull || _pullingClipboard || ctx == null) return;
    final cfg = _config;
    final revision = _deviceRevision;
    bool current() => mounted && revision == _deviceRevision && cfg.token == _config.token &&
        cfg.deviceId == _config.deviceId && cfg.serverUrl == _config.serverUrl;
    bool valid(DeviceInfo peer) {
      if (!_validPeer(cfg, peer, revision)) return false;
      final latest = _devices.where(peer.samePullIdentity).firstOrNull;
      if (latest != null && latest.pullBlocked == null) return true;
      _showSnack(latest?.pullBlocked ?? '设备已变化，请重新选择');
      return false;
    }

    _selectingPull = true;
    try {
      var peers = targetPeers(cfg, _devices);
      if (!cfg.isConfigured || peers.isEmpty) {
        _showSnack(cfg.isConfigured ? '暂无来源，请探测设备或重新配对' : '请先完成扫码配对');
        return;
      }
      final direct = explicit ?? (choose ? null : automaticPullSource(peers));
      if (direct == null && !choose) {
        // Re-read the local TTL snapshot before deciding to open a picker on a long-lived dashboard.
        final latest = targetPeers(cfg, await NativeBridge.getCachedDevices());
        if (!current()) return;
        if (latest.length != peers.length || peers.any((p) => !latest.any(p.samePullIdentity))) {
          await _reloadHistoryAndDevices();
          if (mounted) _showSnack('来源设备已变化，请重新选择');
          return;
        }
        peers = latest;
        setState(() => _devices = latest);
      }
      String? failure;
      if (direct != null && (explicit != null || direct.pullBlocked == null || peers.length == 1)) {
        if (!valid(direct)) return;
        await _handlePullClipboard(direct, () => valid(direct),
          automatic: explicit == null,
          onUnavailable: explicit == null && direct.defaultPullSource && peers.length > 1
              ? (reason) => failure = reason : null,
        );
        if (!current() || failure == null) return;
        peers = targetPeers(cfg, _devices);
        if (!peers.any((p) => p.deviceId != direct.deviceId && p.pullOnline)) {
          _showSnack(failure!);
          return;
        }
      } else if (!choose && !peers.any((p) => p.pullOnline)) {
        if (direct?.pullBlocked != null) {
          _showSnack(direct!.pullBlocked!);
          return;
        }
        final message = await NativeBridge.checkPullSources();
        if (!current()) return;
        if (message.isNotEmpty) {
          _showSnack(message);
          return;
        }
        await _reloadHistoryAndDevices();
        if (!current()) return;
        peers = targetPeers(cfg, _devices);
      }
      if (!ctx.mounted || !current()) return;
      if (peers.isEmpty || !choose && !peers.any((p) => p.pullOnline)) {
        _showSnack('无法确认设备状态，本次未拉取');
        return;
      }
      final selection = await showPullPicker(ctx, peers, failure: failure);
      if (selection == null || !valid(selection.peer)) return;
      final peer = selection.peer;
      if (selection.remember) {
        final saved = await NativeBridge.setDefaultPullSource(peer, true);
        if (!current()) return;
        if (!saved) {
          _showSnack('默认拉取来源未保存，请刷新后重试');
          return;
        }
        await _reloadHistoryAndDevices();
        if (!valid(peer)) return;
      }
      await _handlePullClipboard(peer, () => valid(peer));
    } on Exception {
      if (mounted) _showSnack('无法核对来源设备，请刷新后重试');
    } finally {
      _selectingPull = false;
    }
  }

  Future<void> _discardPullConsent() async {
    if (!_awaitingPullConsent) return;
    _awaitingPullConsent = false;
    await NativeBridge.cancelClipboardPull();
  }

  Future<void> _handlePullClipboard(DeviceInfo peer, bool Function() valid, {
    bool automatic = false,
    ValueChanged<String>? onUnavailable,
  }) async {
    if (_pullingClipboard) return;
    final targetId = peer.deviceId;
    setState(() => _pullingClipboard = true);
    try {
      var res = await NativeBridge.pullClipboard(
        targetDeviceId: targetId, source: peer, automatic: automatic,
      );
      if (res.kind == 'unreachable' && onUnavailable != null) {
        await _reloadHistoryAndDevices();
        if (mounted && valid()) onUnavailable(res.message);
        return;
      }
      _awaitingPullConsent = res.kind == 'wan_choice';
      if (!mounted) return;
      if (_awaitingPullConsent) {
        final ctx = _navKey.currentContext;
        if (ctx == null || !ctx.mounted || !valid()) return;
        final approved = await showDialog<bool>(
          context: ctx,
          builder: (context) => AlertDialog(
            title: const Text('局域网不可达'),
            scrollable: true,
            content: Text(
              '本次是否通过公网在线中转获取「${peer.name}」的剪贴板？不会离线暂存。'
              '\nID：$targetId',
            ),
            actions: [
              TextButton(onPressed: () => Navigator.pop(context, false), child: const Text('取消')),
              FilledButton(onPressed: () => Navigator.pop(context, true), child: const Text('通过公网获取')),
            ],
          ),
        );
        if (approved != true || !valid()) return;
        res = await NativeBridge.pullClipboard(
          targetDeviceId: targetId,
          source: peer,
          allowWan: true,
        );
        _awaitingPullConsent = res.kind == 'wan_choice';
        if (!mounted) return;
      }
      await _reloadHistoryAndDevices();
      if (!mounted) return;
      if (res.ok && res.kind == 'image' && res.savedUri != null) {
        _showSnackWithAction(
          res.message.isNotEmpty ? res.message : '图片已保存到相册',
          actionLabel: '查看',
          onAction: () => _openHistoryUri(res.savedUri!, 'image', ''),
        );
      } else {
        _showSnack(
          res.message.isNotEmpty
              ? res.message
              : (res.error ?? (res.ok ? '拉取请求已处理' : '拉取剪贴板失败')),
        );
      }
    } catch (_) {
      if (mounted) _showSnack('拉取剪贴板失败，请检查来源设备和网络');
    } finally {
      // Close the native prompt before allowing a new pull, even on dismissal.
      await _discardPullConsent();
      if (mounted) setState(() => _pullingClipboard = false);
    }
  }

  Future<void> _handlePushClipboardToPc(DeviceInfo peer, bool Function() valid) async {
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

      if (!valid()) return;
      final res = await NativeBridge.pushClipboardToPc(
        text: clipText,
        targetDeviceId: peer.deviceId,
        target: peer,
      );
      if (!mounted) return;
      if (!res.ok) {
        _showSnack(res.message.isNotEmpty ? res.message : (res.error ?? '发送手机剪贴板失败'));
      }
    } catch (e) {
      _showSnack('发送手机剪贴板失败：$e');
    } finally {
      if (mounted) setState(() => _pushingClipboard = false);
    }
  }

  Timer? _shortcutTimer;
  String? _pendingShortcut;
  Map<Object?, Object?>? _deferredShortcut;
  bool _checkingShortcut = false;

  Future<void> _checkShortcut() async {
    if (_checkingShortcut || !mounted ||
        WidgetsBinding.instance.lifecycleState != AppLifecycleState.resumed) {
      return;
    }
    _checkingShortcut = true;
    _shortcutTimer?.cancel();
    try {
      final deferred = _deferredShortcut;
      _deferredShortcut = null;
      final res = deferred ?? await NativeBridge.checkClipboardShortcut();
      if (!mounted) return;
      if (res != null) {
        _shortcutFeedback(res, checking: true);
      } else if (_pendingShortcut != null) {
        _shortcutFeedback({'state': 'unconfirmed', 'label': _pendingShortcut});
      }
    } catch (_) {
      if (mounted && _pendingShortcut != null) {
        _shortcutFeedback({'state': 'unconfirmed', 'label': _pendingShortcut});
      }
    } finally {
      _checkingShortcut = false;
    }
  }

  Future<void> _handlePinShortcut(String mode, {bool retry = false}) async {
    try {
      final res = await NativeBridge.pinClipboardShortcut(mode, retry: retry);
      if (mounted) _shortcutFeedback(res);
    } catch (_) {
      if (mounted) _shortcutFeedback({'state': 'unconfirmed'});
    }
  }

  void _shortcutFeedback(Map<Object?, Object?> res, {bool checking = false}) {
    final label = res['label'] as String? ?? '快捷方式';
    final state = res['state'];
    _shortcutTimer?.cancel();
    if (state == 'requested' || state == 'busy') {
      _pendingShortcut = label;
      if (!checking) {
        _showSnack(state == 'busy' ? '请先完成「$label」的添加请求' : '已请求添加「$label」，等待桌面确认');
      }
      _shortcutTimer = Timer(const Duration(seconds: 1), _checkShortcut);
      return;
    }
    _pendingShortcut = null;
    if (WidgetsBinding.instance.lifecycleState != AppLifecycleState.resumed) {
      _deferredShortcut = res;
      return;
    }
    if (state == 'pinned') {
      _showSnack('系统显示「$label」已固定，请查看桌面');
    } else if (state == 'existing') {
      _notify(
        '系统已有「$label」的固定记录。当前桌面找不到图标时，可重新请求添加。',
        label: '重新请求',
        action: () => _handlePinShortcut(res['mode'] as String, retry: true),
      );
    } else {
      final reason = switch (state) {
        'unsupported' => '当前桌面不支持直接添加图标',
        'denied' => '系统拒绝了「$label」的添加请求',
        'not_accepted' => '桌面未受理「$label」的添加请求',
        'failed' => '无法发起「$label」的添加请求',
        'callback_only' => '桌面已回应，未能核实「$label」的固定记录',
        _ => '未能确认「$label」是否已固定',
      };
      _notify(
        '$reason。请检查桌面和“创建桌面快捷方式”权限，也可长按 AirClip 图标。',
        label: '应用设置',
        action: () async {
          try {
            if (await NativeBridge.openShortcutSettings()) return;
          } catch (_) {}
          if (mounted) _showSnack('请在系统设置中打开 AirClip 的权限管理');
        },
      );
    }
  }

  Future<void> _showPinShortcutSheet() async {
    final ctx = _navKey.currentContext;
    if (ctx == null || !ctx.mounted) return;
    await showModalBottomSheet<void>(
      context: ctx,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      builder: (sheetCtx) => SafeArea(
        child: SingleChildScrollView(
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
                '添加图标不会读写剪贴板。未看到图标时，请检查系统的“创建桌面快捷方式”权限，也可长按桌面 AirClip 图标发起操作。',
                style: TextStyle(
                  fontSize: 12.5,
                  color: Theme.of(sheetCtx).colorScheme.onSurfaceVariant,
                ),
              ),
              const SizedBox(height: 14),
              ListTile(
                leading: const Icon(Icons.download_rounded),
                title: const Text('拉取剪贴板'),
                subtitle: const Text('从其他设备拉取'),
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
    bool copied;
    try {
      copied = await NativeBridge.copyToClipboard(text);
    } on Exception {
      copied = false;
    }
    if (mounted) _showSnack(copied ? '已复制到剪贴板' : '写入剪贴板失败');
  }

  Future<void> _openHistoryUri(String uri, String kind, String filename) async {
    final mimeHint = switch (kind) {
      'image' => 'image/*',
      'video' => 'video/*',
      _ => null,
    };
    final res = await NativeBridge.openUri(
      uri,
      mimeType: mimeHint,
      filename: filename,
    );
    if ((res['ok'] as bool?) == true) return;
    if (res['needs_install_permission'] == true) {
      final name = (res['filename'] as String?)?.trim().isNotEmpty == true
          ? (res['filename'] as String).trim()
          : (filename.isNotEmpty ? filename : '安装包.apk');
      await _showInstallPermissionDialog(uri, name);
      return;
    }
    _showSnack((res['error'] as String?) ?? '无法打开该文件');
  }

  Future<void> _showInstallPermissionDialog(String uri, String filename) async {
    final ctx = _navKey.currentContext;
    if (ctx == null || !ctx.mounted || _installDialogOpen) return;
    _installDialogOpen = true;
    try {
      final goSettings = await showDialog<bool>(
        context: ctx,
        builder: (dCtx) {
          final scheme = Theme.of(dCtx).colorScheme;
          return AlertDialog(
            icon: Icon(
              Icons.install_mobile_rounded,
              color: scheme.primary,
              size: 30,
            ),
            title: const Text('需要开启安装权限'),
            content: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(
                  '安装「$filename」需要允许 AirClip 安装未知来源应用。',
                  style: const TextStyle(height: 1.45),
                ),
                const SizedBox(height: 12),
                Container(
                  width: double.infinity,
                  padding: const EdgeInsets.all(12),
                  decoration: BoxDecoration(
                    color: scheme.surfaceContainerHighest.withValues(
                      alpha: 0.6,
                    ),
                    borderRadius: BorderRadius.circular(12),
                  ),
                  child: Text(
                    '操作指引：\n'
                    '1. 点击下方「去开启权限」跳转系统设置\n'
                    '2. 打开「允许来自此来源的应用」开关\n'
                    '3. 返回 AirClip，将自动继续安装',
                    style: TextStyle(
                      fontSize: 12.5,
                      height: 1.55,
                      color: scheme.onSurfaceVariant,
                    ),
                  ),
                ),
              ],
            ),
            actions: [
              TextButton(
                onPressed: () => Navigator.pop(dCtx, false),
                child: const Text('取消'),
              ),
              FilledButton.icon(
                onPressed: () => Navigator.pop(dCtx, true),
                icon: const Icon(Icons.settings_rounded, size: 18),
                label: const Text('去开启权限'),
              ),
            ],
          );
        },
      );
      if (goSettings == true) {
        _pendingInstallUri = uri;
        _pendingInstallFilename = filename;
        final opened = await NativeBridge.openInstallPermissionSettings();
        if (!opened && mounted) {
          _showSnack('无法自动打开设置，请前往系统设置 → 应用管理 → AirClip 开启「安装未知应用」');
        }
      }
    } finally {
      _installDialogOpen = false;
    }
  }

  void _onDeviceRemoved(String id) {
    if (!mounted) return;
    _deviceRevision++;
    _confirmedPeer = null;
    RoutePanel.removeLocalRow(id);
    setState(() {
      _devices = _devices.where((d) => d.deviceId != id).toList();
      _lastProbe = null;
      if (_config.defaultTargetId == id) {
        _config = _config.copyWith(defaultTargetId: '', needsTargetSelection: true);
      }
    });
    unawaited(_reloadHistoryAndDevices());
  }

  Future<void> _reloadHistoryAndDevices() async {
    final historyGeneration = _historyGeneration;
    final revision = _deviceRevision;
    try {
      final results = await Future.wait<Object?>([
        NativeBridge.getHistory(),
        NativeBridge.getCachedDevices(),
        NativeBridge.getConfig(),
      ]);
      if (!mounted || revision != _deviceRevision) return;
      final history = results[0] as List<TransferRecord>;
      final devices = results[1] as List<DeviceInfo>;
      setState(() {
        if (historyGeneration == _historyGeneration) _history = history;
        _config = results[2] as AirClipConfig;
        _devices = devices;
      });
    } catch (_) {}
  }

  Future<void> _probeAndRefresh({bool silent = false}) async {
    if (_probing) return;
    if (!_config.isConfigured) {
      if (!silent) _showSnack('请先在「设置 → 本机与设备」扫码配对，或在「网络与传输」手动配置');
      return;
    }
    final revision = _deviceRevision;
    _probeExpiry?.cancel();
    setState(() {
      _probingRevision = revision;
      _lastProbe = null;
    });
    try {
      final summary = await NativeBridge.probeAndRefreshDevices();
      final refreshedCfg = await NativeBridge.getConfig();
      if (!mounted || revision != _deviceRevision) return;
      setState(() {
        _config = refreshedCfg;
        _lastProbe = summary;
        _devices = summary.devices;
      });
      // Match the native peer cache lifetime. A WS update can refresh presence
      // but cannot renew the elapsed time of an earlier HTTP or LAN probe.
      _probeExpiry = Timer(const Duration(seconds: 60), () {
        if (!mounted || _lastProbe != summary) return;
        // Expiring a measurement must not reload history or poll native state.
        setState(() => _lastProbe = null);
      });
      if (!silent) _showSnack(summary.probeMessage);
    } catch (_) {
      if (mounted && revision == _deviceRevision && !silent) _showSnack('连接探测失败，请稍后重试');
    } finally {
      if (mounted && _probingRevision == revision) setState(() => _probingRevision = null);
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
      _deviceRevision++;
      _confirmedPeer = null;
      _lastProbe = null;
      if (res.config != null) {
        if (_config.serverUrl != res.config!.serverUrl || _config.token != res.config!.token) {
          _serverBufferConfig = null;
        }
        _config = res.config!;
      }
      _devices = res.devices;
    });
    _resetRoutes();
    final label = res.pairedTargetName.isNotEmpty
        ? '已配对 ${res.pairedTargetName}，正在探测连接...'
        : '配对配置已导入，正在探测连接...';
    _showSnack(_config.invalidServerUrl ? '已配对，服务器地址无效，公网已停用' : label);
    await _probeAndRefresh(silent: _config.invalidServerUrl);
    if (!_config.isPureLanMode) {
      unawaited(_loadServerBufferConfig());
    }
  }

  Future<void> _openQrScanner() async {
    final nav = _navKey.currentState;
    if (nav == null) return;
    final scanned = await nav.push<String>(
      AirClipPageRoute<String>(
        backgroundColor: Colors.black,
        builder: (_) => const QrScannerPage(),
      ),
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

  // A draft holds just the foreground selection. It has no destination or
  // network permission and must never be replayed by a refresh or pairing.
  List<String> _draft = const [];
  bool _choosingFiles = false;

  Future<void> _pickContent({required bool media}) async {
    if (_choosingFiles) return;
    _choosingFiles = true;
    final cfg = _config;
    try {
      var system = !media;
      List<String>? uris;
      if (media) {
        uris = await _navKey.currentState?.push<List<String>>(
          AirClipPageRoute<List<String>>(
            builder: (_) => MediaPickerPage(
              onFallbackSystemPicker: () => system = true,
            ),
          ),
        );
      }
      if (system && mounted) {
        uris = await NativeBridge.pickDocuments(media: media);
      }
      if (!mounted || uris == null || uris.isEmpty) return;
      final selection = List<String>.unmodifiable(uris);
      setState(() => _draft = selection);
      if (cfg.token != _config.token || cfg.deviceId != _config.deviceId ||
          cfg.serverUrl != _config.serverUrl || _tabIndex != 0 ||
          WidgetsBinding.instance.lifecycleState != AppLifecycleState.resumed) {
        return;
      }
      await _dispatchDraft();
    } on PlatformException catch (error) {
      if (mounted) _showSnack(error.message ?? '无法打开文件选择器');
    } finally {
      _choosingFiles = false;
    }
  }

  Future<void> _continueDraft() async {
    if (_choosingFiles || _draft.isEmpty) return;
    _choosingFiles = true;
    try {
      await _dispatchDraft();
    } finally {
      _choosingFiles = false;
    }
  }

  Future<void> _dispatchDraft() async {
    final selection = _draft;
    if (!_config.isConfigured || targetPeers(_config, _devices).isEmpty) {
      _showSnack('请先添加设备，已保留本次选择');
      return;
    }
    await _withTarget('发送文件到', (peer, valid) async {
      if (!identical(_draft, selection) || !valid() ||
          WidgetsBinding.instance.lifecycleState != AppLifecycleState.resumed) {
        return;
      }
      // Consume before crossing the bridge. A lost reply must not offer retry.
      setState(() => _draft = const []);
      try {
        final res = await NativeBridge.sendUris(selection, peer);
        if (mounted && res['ok'] != true) {
          _showSnack((res['error'] as String?) ?? '未能提交，请核对传输记录');
        }
      } on PlatformException {
        if (mounted) _showSnack('提交结果未知，请核对传输记录');
      }
    });
  }

  Future<void> _choosePinnedDevice() async {
    final ctx = _navKey.currentContext;
    if (ctx == null) return;
    final cfg = _config;
    final revision = _deviceRevision;
    final peers = targetPeers(cfg, _devices);
    final id = await showTargetPicker(ctx, peers: peers,
        pinnedId: cfg.defaultTargetId, title: '置顶设备', settings: true);
    if (!mounted || id == null || id == cfg.defaultTargetId) return;
    if (revision != _deviceRevision || cfg.token != _config.token) return;
    if (id.isNotEmpty && !_validPeer(cfg,
        peers.singleWhere((d) => d.deviceId == id), revision)) {
      return;
    }
    try {
      final peer = peers.where((d) => d.deviceId == id).firstOrNull;
      final binding = peer ?? peers.firstOrNull;
      final updated = await NativeBridge.saveConfig({
        'default_target_id': id,
        if (binding != null && binding.pullEpoch != null) ...{
          'epoch': binding.pullEpoch,
          'revision': binding.pullRevision,
          if (peer != null) 'lan_cert_fp': peer.lanCertFp,
        },
      });
      if (!mounted || revision != _deviceRevision) return;
      if (updated.defaultTargetId != id || !updated.isConfigured) {
        _showSnack('置顶设置未保存，请刷新后重试');
        return;
      }
      setState(() {
        _deviceRevision++;
        _confirmedPeer = null;
        _config = updated;
      });
      _showSnack(id.isEmpty ? '已取消置顶' : '已置顶，多台设备时仍需每次选择');
    } on PlatformException {
      _showSnack('置顶设置未保存，请刷新后重试');
    }
  }

  Future<void> _saveDeviceName(String name) async {
    if (name.isEmpty) {
      _showSnack('本机名称不能为空');
      return;
    }
    try {
      final updated = await NativeBridge.saveConfig({'device_name': name});
      if (!mounted) return;
      if (updated.deviceName != name) {
        _showSnack('本机名称未保存，请重试');
        return;
      }
      setState(() => _config = _config.copyWith(deviceName: name));
      _showSnack('本机名称已保存');
    } on PlatformException {
      _showSnack('本机名称未保存，请重试');
    }
  }

  Future<void> _saveServerSettings({
    required String serverUrl,
    required String token,
  }) async {
    final updated = await NativeBridge.saveConfig({
      'server_url': serverUrl,
      'token': token,
    });
    if (!mounted) return;
    final changed = updated.token != _config.token || updated.serverUrl != _config.serverUrl;
    setState(() {
      if (changed) {
        _deviceRevision++;
        _confirmedPeer = null;
        _lastProbe = null;
        _devices = const [];
        _serverBufferConfig = null;
      }
      _config = updated;
    });
    if (changed) _resetRoutes();
    _showSnack(updated.invalidServerUrl ? '已保存，服务器地址无效，公网已停用' : '配置已保存，正在探测连接...');
    await _probeAndRefresh(silent: updated.invalidServerUrl);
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

  void _historyRemoved(Set<String> ids) {
    // Invalidate reads started before the local commit, including resume/bootstrap.
    _historyGeneration++;
    setState(() {
      _history = _history.where((r) => !ids.contains(r.historyId)).toList();
    });
    unawaited(_reloadHistoryAndDevices());
  }

  void _showSnack(String message) => _notify(message);
  void _notify(String message, {String? label, VoidCallback? action}) {
    final overlay = _navKey.currentState?.overlay;
    if (!mounted || overlay == null) return;
    _hideNotice?.cancel();
    _notice?.remove();
    void close() {
      _notice?.remove();
      _notice = null;
    }

    _notice = OverlayEntry(
      builder: (context) {
        final s = Theme.of(context).colorScheme;
        return Positioned(
          top: 0,
          left: 12,
          right: 12,
          child: SafeArea(
            bottom: false,
            child: Align(
              alignment: Alignment.topCenter,
              child: Padding(
                padding: const EdgeInsets.only(top: 8),
                child: IgnorePointer(
                  ignoring: action == null,
                  child: Material(
                    color: s.primaryContainer,
                    elevation: 3,
                    shadowColor: s.shadow.withValues(alpha: .22),
                    borderRadius: BorderRadius.circular(22),
                    child: Padding(
                      padding: const EdgeInsets.symmetric(
                        horizontal: 16,
                        vertical: 10,
                      ),
                      child: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Flexible(
                            child: Semantics(
                              liveRegion: true,
                              child: Text(
                                message,
                                style: TextStyle(
                                  color: s.onPrimaryContainer,
                                  fontWeight: FontWeight.w600,
                                ),
                              ),
                            ),
                          ),
                          if (action != null)
                            TextButton(
                              onPressed: () {
                                close();
                                action();
                              },
                              child: Text(label!),
                            ),
                        ],
                      ),
                    ),
                  ),
                ),
              ),
            ),
          ),
        );
      },
    );
    overlay.insert(_notice!);
    _hideNotice = Timer(
      Duration(milliseconds: action == null ? 1500 : 5000),
      close,
    );
  }

  void _showSnackWithAction(
    String message, {
    required String actionLabel,
    required VoidCallback onAction,
  }) {
    _notify(message, label: actionLabel, action: onAction);
  }

  @override
  Widget build(BuildContext context) {
    final seed = _config.seedColor;
    final peers = targetPeers(_config, _devices);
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
              statusBarIconBrightness: isDark
                  ? Brightness.light
                  : Brightness.dark,
              systemNavigationBarColor: scheme.surfaceContainerLow,
              systemNavigationBarIconBrightness: isDark
                  ? Brightness.light
                  : Brightness.dark,
            ),
            child: Scaffold(
              extendBody: true,
              body: Stack(
                children: [
                  SafeArea(
                    bottom: false,
                    child: IndexedStack(
                      index: _tabIndex,
                      children: [
                        RepaintBoundary(
                          child: DashboardPage(
                            config: _config.copyWith(
                              needsTargetSelection: _needsConfirmation(_config, peers),
                            ),
                            devices: peers,
                            lastProbe: _lastProbe,
                            probing: _probing,
                            receiverState: _receiverState,
                            pullingClipboard: _pullingClipboard,
                            pushingClipboard: _pushingClipboard,
                            lanOutbox: _config.isConfigured
                                ? LanOutboxPanel(
                                    key: _outbox,
                                    revision: _deviceRevision,
                                    notify: _showSnack,
                                  )
                                : null,
                            onProbe: () {
                              _outbox.currentState?.refresh();
                              unawaited(_probeAndRefresh(silent: false));
                            },
                            onPullClipboard: () => _startPull(),
                            onChoosePullSource: () => _startPull(choose: true),
                            onPushClipboardToPc: () => _withTarget(
                              '发送手机剪贴板到', _handlePushClipboardToPc,
                            ),
                            onPinShortcutMenu: _showPinShortcutSheet,
                            onPickMedia: () => _pickContent(media: true),
                            onPickFiles: () => _pickContent(media: false),
                            selectedCount: _draft.length,
                            onContinue: _continueDraft,
                            onDiscard: () {
                              if (!_choosingFiles) setState(() => _draft = const []);
                            },
                            onOpenPairing: _openQrScanner,
                            onConfigureServer: () => _settingsKey.currentState?.openNetworkSettings(),
                          ),
                        ),
                        RepaintBoundary(
                          child: HistoryPage(
                            visible: _tabIndex == 1,
                            revision: _deviceRevision,
                            showLanReceipts: _config.isConfigured,
                            activeBatches: _batches,
                            records: _history,
                            onRefresh: _reloadHistoryAndDevices,
                            onRemoved: _historyRemoved,
                            onCopyText: _copyHistoryText,
                            onOpenUri: _openHistoryUri,
                          ),
                        ),
                        RepaintBoundary(
                          child: SettingsPage(
                            key: _settingsKey,
                            config: _config,
                            hasNotificationPermission: _hasNotifPerm,
                            overlayAllowed: _overlayAllowed,
                            onSaveDeviceName: _saveDeviceName,
                            serverBufferConfig: _serverBufferConfig,
                            savingServerBuffer: _savingServerBuffer,
                            onDeviceRemoved: _onDeviceRemoved,
                            onPullFromDevice: (peer) => _startPull(explicit: peer),
                            onSaveServerSettings: _saveServerSettings,
                            onSaveVpsBufferMb: _saveVpsBufferMb,
                            onScanQr: _openQrScanner,
                            onPastePairingUri: _openPastePairingDialog,
                            onPinShortcut: _handlePinShortcut,
                            onChangeThemeMode: _changeThemeMode,
                            onChangeSeedColor: _changeSeedColor,
                            onChoosePinnedDevice: _choosePinnedDevice,
                            onDeviceEdited: () {
                              if (!mounted) return;
                              _deviceRevision++;
                              _confirmedPeer = null;
                              _lastProbe = null;
                              unawaited(_reloadHistoryAndDevices());
                              unawaited(RoutePanel.sync());
                            },
                            onToggleExcludeFromRecents:
                                _toggleExcludeFromRecents,
                            onChangeLanTimeout: _changeLanTimeout,
                            onChangeRelayMaxThreads: _changeRelayMaxThreads,
                            onRequestNotificationPermission:
                                _requestNotificationPermission,
                          ),
                        ),
                      ],
                    ),
                  ),
                  Align(
                    alignment: Alignment.bottomCenter,
                    child: Column(
                      mainAxisSize: MainAxisSize.min,
                      children: [
                        FlCapsuleNavBar(
                          selectedIndex: _tabIndex,
                          onSelected: (idx) {
                            setState(() => _tabIndex = idx);
                            if (idx == 0) _outbox.currentState?.refresh();
                            if (idx == 1) _reloadHistoryAndDevices();
                            if (idx == 2 && _config.effectiveVpsEnabled) {
                              _loadServerBufferConfig();
                            }
                          },
                          items: [
                            const FlCapsuleNavItem(
                              label: '首页',
                              icon: Icons.home_outlined,
                              selectedIcon: Icons.home_rounded,
                            ),
                            FlCapsuleNavItem(
                              label: '传输',
                              badgeCount: _batches,
                              icon: Icons.history_outlined,
                              selectedIcon: Icons.history_rounded,
                            ),
                            const FlCapsuleNavItem(
                              label: '设置',
                              icon: Icons.tune_outlined,
                              selectedIcon: Icons.tune_rounded,
                            ),
                          ],
                        ),
                      ],
                    ),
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
