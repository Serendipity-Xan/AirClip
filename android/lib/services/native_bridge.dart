import 'dart:async';

import 'package:flutter/services.dart';

import '../models/airclip_models.dart';

/// [active] describes the local foreground service, not peer connectivity.
typedef BackgroundOnlineState = ({bool enabled, bool active, String message});

typedef LanReceiveSummary = ({
  String key,
  String historyId,
  int failed,
  String reason,
  int total,
  int saved,
  int pending,
  bool cancelled,
  bool unconfirmed,
});

typedef LanOutboxCard = ({
  String id,
  String title,
  List<String> items,
  bool canResume,
  bool hasPartial,
  String hint,
});

enum LanOutboxAction { check, resume, resumePartial, remove }

class NativeBridge {
  NativeBridge._();

  static const MethodChannel _method = MethodChannel('com.airclip/native');
  static const EventChannel _events = EventChannel('com.airclip/events');

  static Stream<Map<Object?, Object?>> get events =>
      _events.receiveBroadcastStream().map((event) {
        if (event is Map<Object?, Object?>) return event;
        return const <Object?, Object?>{};
      });

  static Future<BootstrapState?> getBootstrapState() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'getBootstrapState',
    );
    if (res == null) return null;
    final cfgMap = res['config'] as Map<Object?, Object?>?;
    final rawDevices = res['devices'] as List? ?? const [];
    final rawHistory = res['history'] as List? ?? const [];
    final rawRx = res['receiver_state'] as Map<Object?, Object?>?;
    final rawProgress =
        res['active_transfer_progress'] as Map<Object?, Object?>?;
    final rawInstall = res['pending_install_prompt'] as Map<Object?, Object?>?;
    return BootstrapState(
      config: cfgMap != null
          ? AirClipConfig.fromMap(cfgMap)
          : AirClipConfig.empty(),
      devices: rawDevices
          .whereType<Map<Object?, Object?>>()
          .map(DeviceInfo.fromMap)
          .toList(),
      history: rawHistory
          .whereType<Map<Object?, Object?>>()
          .map(TransferRecord.fromMap)
          .toList(),
      hasNotificationPermission:
          (res['has_notification_permission'] as bool?) ?? true,
      receiverState: rawRx != null
          ? ReceiverState.fromMap(rawRx)
          : ReceiverState.stopped(),
      activeTransferProgress: rawProgress != null
          ? TransferProgress.fromMap(rawProgress)
          : null,
      pendingInstallPrompt: rawInstall,
      pendingPairingUri: res['pending_pairing_uri'] as String?,
    );
  }

  static Future<List<LanReceiveSummary>> lanReceiveSummaries() async {
    final rows = await _method.invokeListMethod<Object?>('lanReceiveSummaries');
    final summaries = <LanReceiveSummary>[];
    final shortKey = RegExp(r'^[0-9a-f]{12}$');
    final identity = RegExp(r'^[0-9a-f]{64}$');
    final seen = <String>{};
    for (final row in (rows ?? const []).take(20)) {
      if (row is! Map<Object?, Object?>) continue;
      if (row case {
        'key': String key,
        'total': int total,
        'saved': int saved,
        'pending': int pending,
        'cancelled': bool cancelled,
        'unconfirmed': bool unconfirmed,
      } when shortKey.hasMatch(key) && total > 0 && saved >= 0 &&
          saved < total && pending >= 0 && pending <= total - saved) {
        final historyId = row['history_id'];
        final failed = row['failed'] ?? 0;
        final reason = row['reason'] ?? '';
        if (failed is! int || failed < 0 || failed > total - saved - pending ||
            saved + pending + failed == 0 || reason is! String ||
            (failed > 0 && reason.isEmpty) || historyId is! String ||
            !identity.hasMatch(historyId) || !seen.add(historyId)) {
          continue;
        }
        summaries.add((
          key: key,
          historyId: historyId,
          failed: failed,
          reason: reason,
          total: total,
          saved: saved,
          pending: pending,
          cancelled: cancelled,
          unconfirmed: unconfirmed,
        ));
      }
    }
    return summaries;
  }

  static Future<List<LanOutboxCard>> lanOutboxCards() async {
    final rows = await _method.invokeListMethod<Object?>('lanOutboxCards');
    final cards = <LanOutboxCard>[];
    final ids = <String>{};
    for (final row in rows ?? const []) {
      if (row case {
        'id': String id,
        'title': String title,
        'items': List<Object?> items,
      } when id.isNotEmpty && title.isNotEmpty && items.isNotEmpty && ids.add(id)) {
        cards.add((
          id: id,
          title: title,
          items: List<String>.from(items),
          canResume: row['canResume'] == true,
          hasPartial: row['hasPartial'] == true,
          hint: row['hint'] as String? ?? '',
        ));
      } else {
        throw const FormatException('无法识别局域网发送记录');
      }
    }
    return cards;
  }

  static Future<String> lanOutboxAction(String id, LanOutboxAction action) async {
    final message = await _method.invokeMethod<String>('lanOutboxAction', {
      'id': id,
      'action': action.name,
    });
    return (message == null || message.trim().isEmpty)
        ? '操作结果不明，请先核对，不要重复发送'
        : message;
  }

  static Future<AirClipConfig> getConfig() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>('getConfig');
    if (res == null) return AirClipConfig.empty();
    return AirClipConfig.fromMap(res);
  }

  static Future<AirClipConfig> saveConfig(Map<String, Object?> updates) async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'saveConfig',
      updates,
    );
    if (res == null) return AirClipConfig.empty();
    return AirClipConfig.fromMap(res);
  }

  static Future<PairingApplyResult> parseAndApplyPairingUri(String uri) async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'parseAndApplyPairingUri',
      {'uri': uri},
    );
    if (res == null) {
      return const PairingApplyResult(ok: false, error: '配对解析失败');
    }
    final ok = (res['ok'] as bool?) ?? false;
    if (!ok) {
      return PairingApplyResult(
        ok: false,
        error: (res['error'] as String?) ?? '无效的配对链接',
      );
    }
    final cfgMap = res['config'] as Map<Object?, Object?>?;
    final rawDevices = res['devices'] as List? ?? const [];
    return PairingApplyResult(
      ok: true,
      config: cfgMap != null ? AirClipConfig.fromMap(cfgMap) : null,
      devices: rawDevices
          .whereType<Map<Object?, Object?>>()
          .map(DeviceInfo.fromMap)
          .toList(),
      pairedTargetName: (res['paired_target_name'] as String?) ?? '',
    );
  }

  static Future<BackgroundOnlineState> getBackgroundOnline() async =>
      _backgroundOnlineState(await _method.invokeMethod('getBackgroundOnline'));

  static Future<BackgroundOnlineState> setBackgroundOnline(bool enabled) async =>
      _backgroundOnlineState(
        await _method.invokeMethod('setBackgroundOnline', {'enabled': enabled}),
      );

  static BackgroundOnlineState _backgroundOnlineState(Object? result) {
    if (result case {
      'enabled': bool enabled,
      'active': bool active,
      'message': String message,
    }) {
      return (enabled: enabled, active: active, message: message.trim());
    }
    throw const FormatException('无法识别后台服务状态');
  }

  static Future<bool> setExcludeFromRecents(bool enabled) async {
    final res = await _method.invokeMethod<bool>('setExcludeFromRecents', {
      'enabled': enabled,
    });
    return res ?? enabled;
  }

  static Future<List<DeviceInfo>> getCachedDevices() async {
    final res = await _method.invokeMethod<List<Object?>>('getCachedDevices');
    if (res == null) return const [];
    return res
        .whereType<Map<Object?, Object?>>()
        .map(DeviceInfo.fromMap)
        .toList();
  }

  static Future<ProbeSummary> probeAndRefreshDevices() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'probeAndRefreshDevices',
    );
    if (res == null) {
      return const ProbeSummary(
        vpsReachable: false,
        vpsLatencyMs: -1,
        vpsError: '无法获取探测结果',
        udpDiscoveredCount: 0,
        devices: [],
      );
    }
    return ProbeSummary.fromMap(res);
  }

  static Future<List<TransferRecord>> getHistory() async {
    final res = await _method.invokeMethod<List<Object?>>('getHistory');
    if (res == null) return const [];
    return res
        .whereType<Map<Object?, Object?>>()
        .map(TransferRecord.fromMap)
        .toList();
  }

  static Future<void> removeHistory({
    required bool received,
    required List<String> records,
    required List<String> batches,
  }) async {
    final removed = await _method.invokeMethod<bool>('removeHistory', {
      'received': received,
      'records': records,
      'batches': batches,
    });
    if (removed != true) throw StateError('移除记录失败');
  }

  static Future<String?> checkSendTargets() async {
    try {
      return await _method.invokeMethod<String>('checkSendTargets');
    } on PlatformException {
      return '无法确认设备状态，请重新选择';
    }
  }

  static Future<Map<Object?, Object?>> sendText(
    String text, {
    String? targetDeviceId,
    String syncSource = 'share',
  }) async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>('sendText', {
      'text': text,
      'sync_source': syncSource,
      if (targetDeviceId != null && targetDeviceId.isNotEmpty)
        'target_device_id': targetDeviceId,
    });
    return res ?? const {'ok': false};
  }

  static Future<ReceiverState> getReceiverState() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'getReceiverState',
    );
    if (res == null) return ReceiverState.stopped();
    return ReceiverState.fromMap(res);
  }

  static Future<void> cancelClipboardPull() async {
    try {
      await _method.invokeMethod<void>('cancelClipboardPull');
    } on MissingPluginException {
      // Older hosts have no pending consent to discard.
    } on PlatformException {
      // The native consent deadline still applies if the channel closes.
    }
  }

  static Map<String, Object?> _pullBinding(DeviceInfo peer) => {
    'lan_cert_fp': peer.lanCertFp,
    'epoch': peer.pullEpoch,
    'revision': peer.pullRevision,
  };

  static Future<bool> setDefaultPullSource(DeviceInfo peer, bool enabled) async =>
      await _method.invokeMethod<bool>('setDefaultPullSource', {
        'target_device_id': peer.deviceId,
        ..._pullBinding(peer),
        'enabled': enabled,
      }) == true;

  static Future<String> checkPullSources() async =>
      await _method.invokeMethod<String>('checkPullSources') ?? '无法确认设备状态，本次未拉取';

  static Future<ClipboardActionResult> pullClipboard({
    required String targetDeviceId,
    DeviceInfo? source,
    bool automatic = false,
    bool allowWan = false,
  }) async {
    if (targetDeviceId.isEmpty || targetDeviceId != targetDeviceId.trim() ||
        source != null && source.deviceId != targetDeviceId) {
      throw ArgumentError('请选择剪贴板来源设备');
    }
    // Preserve the Android channel name for all source platforms.
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('pullClipboardFromPc', {
          'target_device_id': targetDeviceId,
          if (source != null) ..._pullBinding(source),
          if (automatic) 'automatic': true,
          if (allowWan) 'allow_wan': true,
        });
    if (res == null) {
      return const ClipboardActionResult(
        ok: false,
        direction: 'pull',
        kind: 'error',
        message: '拉取剪贴板失败',
        error: '无法调用原生传输引擎',
      );
    }
    return ClipboardActionResult.fromMap(res);
  }

  static Map<String, Object?> _sendBinding(DeviceInfo peer) => {
    'send_fp': peer.lanCertFp,
    'send_epoch': peer.pullEpoch,
    'send_revision': peer.pullRevision,
  };

  static Future<ClipboardActionResult> pushClipboardToPc({
    DeviceInfo? target,
    String? text,
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('pushClipboardToPc', {
          if (target != null) ..._sendBinding(target),
          if (text != null) 'text': text,
          if (targetDeviceId != null && targetDeviceId.isNotEmpty)
            'target_device_id': targetDeviceId,
        });
    if (res == null) {
      return const ClipboardActionResult(
        ok: false,
        direction: 'push',
        kind: 'error',
        message: '发送手机剪贴板失败',
        error: '无法调用原生传输引擎',
      );
    }
    return ClipboardActionResult.fromMap(res);
  }

  static Future<bool> isPinShortcutSupported() async {
    final res = await _method.invokeMethod<bool>('isPinShortcutSupported');
    return res ?? false;
  }

  static Future<Map<Object?, Object?>> pinClipboardShortcut(String mode) async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'pinClipboardShortcut',
      {'mode': mode},
    );
    return res ?? const {'ok': false, 'error': '无法添加桌面快捷方式'};
  }

  static Future<ServerBufferConfig> getServerConfig() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'getServerConfig',
    );
    if (res == null) {
      return const ServerBufferConfig(
        ok: false,
        maxOfflineMb: 50,
        error: '获取服务器配置失败',
      );
    }
    return ServerBufferConfig.fromMap(res);
  }

  static Future<ServerBufferConfig> updateServerConfig(
    int maxOfflineMb, [
    int ttl = 0,
  ]) async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'updateServerConfig',
      {'max_offline_mb': maxOfflineMb, 'offline_ttl_seconds': ttl},
    );
    if (res == null) {
      return const ServerBufferConfig(
        ok: false,
        maxOfflineMb: 50,
        error: '更新服务器配置失败',
      );
    }
    return ServerBufferConfig.fromMap(res);
  }

  static Future<Map<Object?, Object?>> pullPendingItems() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'pullPendingItems',
    );
    return res ?? const {'ok': false, 'pulled_count': 0};
  }

  static Future<bool> copyToClipboard(String text) async {
    final res = await _method.invokeMethod<bool>('copyToClipboard', {
      'text': text,
    });
    return res ?? false;
  }

  static Future<Map<Object?, Object?>> openUri(
    String uri, {
    String? mimeType,
    String? filename,
  }) async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>('openUri', {
      'uri': uri,
      if (mimeType != null && mimeType.isNotEmpty) 'mime_type': mimeType,
      if (filename != null && filename.isNotEmpty) 'filename': filename,
    });
    return res ?? const {'ok': false, 'error': '无法打开文件'};
  }

  static Future<bool> canRequestPackageInstalls() async {
    final res = await _method.invokeMethod<bool>('canRequestPackageInstalls');
    return res ?? true;
  }

  static Future<bool> openInstallPermissionSettings() async {
    final res = await _method.invokeMethod<bool>(
      'openInstallPermissionSettings',
    );
    return res ?? false;
  }

  static Future<Map<Object?, Object?>?> consumePendingInstallPrompt() async {
    return _method.invokeMethod<Map<Object?, Object?>>(
      'consumePendingInstallPrompt',
    );
  }

  static Future<Map<Object?, Object?>> pickMediaAndSend({
    DeviceInfo? target,
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('pickMediaAndSend', {
          if (target != null) ..._sendBinding(target),
          if (targetDeviceId != null && targetDeviceId.isNotEmpty)
            'target_device_id': targetDeviceId,
        });
    return res ?? const {'ok': false};
  }

  static Future<Map<Object?, Object?>> pickFilesAndSend({
    DeviceInfo? target,
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('pickFilesAndSend', {
          if (target != null) ..._sendBinding(target),
          if (targetDeviceId != null && targetDeviceId.isNotEmpty)
            'target_device_id': targetDeviceId,
        });
    return res ?? const {'ok': false};
  }

  static Future<TransferProgress?> getActiveTransferProgress() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'getActiveTransferProgress',
    );
    if (res == null) return null;
    return TransferProgress.fromMap(res);
  }

  static Future<Map<Object?, Object?>> checkMediaPermission() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'checkMediaPermission',
    );
    return res ?? const {'granted': false, 'partial': false};
  }

  static Future<Map<Object?, Object?>> requestMediaPermission() async {
    final res = await _method.invokeMethod<Map<Object?, Object?>>(
      'requestMediaPermission',
    );
    return res ?? const {'granted': false, 'partial': false};
  }

  static Future<List<MediaBucketInfo>> listMediaBuckets({
    String filter = 'all',
  }) async {
    final raw = await _method.invokeMethod<List<Object?>>('listMediaBuckets', {
      'filter': filter,
    });
    if (raw == null) return const [];
    return raw
        .whereType<Map<Object?, Object?>>()
        .map(MediaBucketInfo.fromMap)
        .toList();
  }

  static Future<List<MediaItemInfo>> listMediaItems({
    String bucketId = '__all__',
    String filter = 'all',
    int offset = 0,
    int limit = 80,
  }) async {
    final raw = await _method.invokeMethod<List<Object?>>('listMediaItems', {
      'bucket_id': bucketId,
      'filter': filter,
      'offset': offset,
      'limit': limit,
    });
    if (raw == null) return const [];
    return raw
        .whereType<Map<Object?, Object?>>()
        .map(MediaItemInfo.fromMap)
        .toList();
  }

  static Future<Uint8List?> getMediaThumbnail({
    required int id,
    required String kind,
    int size = 256,
  }) async {
    return _method.invokeMethod<Uint8List>('getMediaThumbnail', {
      'id': id,
      'kind': kind,
      'size': size,
    });
  }

  static Future<Map<Object?, Object?>> sendMediaUris(
    List<String> uris, {
    DeviceInfo? target,
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('sendMediaUris', {
          if (target != null) ..._sendBinding(target),
          'uris': uris,
          if (targetDeviceId != null && targetDeviceId.isNotEmpty)
            'target_device_id': targetDeviceId,
        });
    return res ?? const {'ok': false};
  }

  static Future<bool> hasNotificationPermission() async {
    final res = await _method.invokeMethod<bool>('hasNotificationPermission');
    return res ?? true;
  }

  static Future<bool> requestNotificationPermission() async {
    final res = await _method.invokeMethod<bool>(
      'requestNotificationPermission',
    );
    return res ?? false;
  }

  static Future<String?> consumePendingPairingUri() async {
    return _method.invokeMethod<String?>('consumePendingPairingUri');
  }
}
