import 'dart:async';

import 'package:flutter/services.dart';

import '../models/airclip_models.dart';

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

  static Future<void> clearHistory() async {
    await _method.invokeMethod<void>('clearHistory');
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

  static Future<ClipboardActionResult> pullClipboardFromPc({
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('pullClipboardFromPc', {
          if (targetDeviceId != null && targetDeviceId.isNotEmpty)
            'target_device_id': targetDeviceId,
        });
    if (res == null) {
      return const ClipboardActionResult(
        ok: false,
        direction: 'pull',
        kind: 'error',
        message: '获取电脑剪贴板失败',
        error: '无法调用原生传输引擎',
      );
    }
    return ClipboardActionResult.fromMap(res);
  }

  static Future<ClipboardActionResult> pushClipboardToPc({
    String? text,
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('pushClipboardToPc', {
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
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('pickMediaAndSend', {
          if (targetDeviceId != null && targetDeviceId.isNotEmpty)
            'target_device_id': targetDeviceId,
        });
    return res ?? const {'ok': false};
  }

  static Future<Map<Object?, Object?>> pickFilesAndSend({
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('pickFilesAndSend', {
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
    String? targetDeviceId,
  }) async {
    final res = await _method
        .invokeMethod<Map<Object?, Object?>>('sendMediaUris', {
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
