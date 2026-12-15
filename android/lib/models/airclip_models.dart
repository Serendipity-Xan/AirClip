import 'package:flutter/material.dart';

class AirClipConfig {
  const AirClipConfig({
    required this.deviceId,
    required this.deviceName,
    required this.serverUrl,
    required this.token,
    required this.manualLanAddr,
    required this.defaultTargetId,
    required this.askWhenMultiple,
    required this.lanProbeTimeoutMs,
    required this.excludeFromRecents,
    required this.themeMode,
    required this.seedColorValue,
    this.autoSyncClipboardOnResume = true,
    this.receiverAutoSleepMinutes = 0,
    this.clipboardSyncEnabled = false,
    this.relayMaxThreads = 6,
  });

  final String deviceId;
  final String deviceName;
  final String serverUrl;
  final String token;
  final String manualLanAddr;
  final String defaultTargetId;
  final bool askWhenMultiple;
  final int lanProbeTimeoutMs;
  final bool excludeFromRecents;
  final ThemeMode themeMode;
  final int seedColorValue;
  final bool autoSyncClipboardOnResume;
  final int receiverAutoSleepMinutes;
  final bool clipboardSyncEnabled;
  final int relayMaxThreads;

  bool get isConfigured => token.trim().isNotEmpty;

  bool get isPureLanMode => isConfigured && serverUrl.trim().isEmpty;

  Color get seedColor => Color(seedColorValue);

  factory AirClipConfig.empty() => const AirClipConfig(
        deviceId: '',
        deviceName: 'Android',
        serverUrl: '',
        token: '',
        manualLanAddr: '',
        defaultTargetId: '',
        askWhenMultiple: true,
        lanProbeTimeoutMs: 300,
        excludeFromRecents: false,
        themeMode: ThemeMode.system,
        seedColorValue: 0xFF4F6BED,
        autoSyncClipboardOnResume: true,
        receiverAutoSleepMinutes: 0,
        clipboardSyncEnabled: false,
        relayMaxThreads: 6,
      );

  factory AirClipConfig.fromMap(Map<Object?, Object?> map) {
    final modeStr = (map['theme_mode'] as String?) ?? 'system';
    final themeMode = switch (modeStr) {
      'light' => ThemeMode.light,
      'dark' => ThemeMode.dark,
      _ => ThemeMode.system,
    };
    final sleepRaw = ((map['receiver_auto_sleep_minutes'] as num?) ?? 0).toInt();
    final sleepMins = (sleepRaw == 0 || sleepRaw == 15 || sleepRaw == 30) ? sleepRaw : 0;
    final threadsRaw = ((map['relay_max_threads'] as num?) ?? 6).toInt();
    final relayThreads = threadsRaw.clamp(1, 12);
    return AirClipConfig(
      deviceId: (map['device_id'] as String?) ?? '',
      deviceName: (map['device_name'] as String?) ?? 'Android',
      serverUrl: (map['server_url'] as String?) ?? '',
      token: (map['token'] as String?) ?? '',
      manualLanAddr: (map['manual_lan_addr'] as String?) ?? '',
      defaultTargetId: (map['default_target_id'] as String?) ?? '',
      askWhenMultiple: (map['ask_when_multiple'] as bool?) ?? true,
      lanProbeTimeoutMs: ((map['lan_probe_timeout_ms'] as num?) ?? 300).toInt(),
      excludeFromRecents: (map['exclude_from_recents'] as bool?) ?? false,
      themeMode: themeMode,
      seedColorValue: ((map['seed_color'] as num?) ?? 0xFF4F6BED).toInt(),
      autoSyncClipboardOnResume:
          (map['auto_sync_clipboard_on_resume'] as bool?) ?? true,
      receiverAutoSleepMinutes: sleepMins,
      clipboardSyncEnabled:
          (map['clipboard_sync_enabled'] as bool?) ?? false,
      relayMaxThreads: relayThreads,
    );
  }

  AirClipConfig copyWith({
    String? deviceId,
    String? deviceName,
    String? serverUrl,
    String? token,
    String? manualLanAddr,
    String? defaultTargetId,
    bool? askWhenMultiple,
    int? lanProbeTimeoutMs,
    bool? excludeFromRecents,
    ThemeMode? themeMode,
    int? seedColorValue,
    bool? autoSyncClipboardOnResume,
    int? receiverAutoSleepMinutes,
    bool? clipboardSyncEnabled,
    int? relayMaxThreads,
  }) {
    return AirClipConfig(
      deviceId: deviceId ?? this.deviceId,
      deviceName: deviceName ?? this.deviceName,
      serverUrl: serverUrl ?? this.serverUrl,
      token: token ?? this.token,
      manualLanAddr: manualLanAddr ?? this.manualLanAddr,
      defaultTargetId: defaultTargetId ?? this.defaultTargetId,
      askWhenMultiple: askWhenMultiple ?? this.askWhenMultiple,
      lanProbeTimeoutMs: lanProbeTimeoutMs ?? this.lanProbeTimeoutMs,
      excludeFromRecents: excludeFromRecents ?? this.excludeFromRecents,
      themeMode: themeMode ?? this.themeMode,
      seedColorValue: seedColorValue ?? this.seedColorValue,
      autoSyncClipboardOnResume:
          autoSyncClipboardOnResume ?? this.autoSyncClipboardOnResume,
      receiverAutoSleepMinutes:
          receiverAutoSleepMinutes ?? this.receiverAutoSleepMinutes,
      clipboardSyncEnabled:
          clipboardSyncEnabled ?? this.clipboardSyncEnabled,
      relayMaxThreads: relayMaxThreads ?? this.relayMaxThreads,
    );
  }

  static String themeModeToWire(ThemeMode mode) => switch (mode) {
        ThemeMode.light => 'light',
        ThemeMode.dark => 'dark',
        ThemeMode.system => 'system',
      };
}

class DeviceInfo {
  const DeviceInfo({
    required this.deviceId,
    required this.name,
    required this.platform,
    required this.online,
    required this.lanAddrs,
    required this.lanCertFp,
    required this.lastSeen,
    required this.lanReachable,
    required this.lanLatencyMs,
    required this.bestLanAddr,
  });

  final String deviceId;
  final String name;
  final String platform;
  final bool online;
  final List<String> lanAddrs;
  final String lanCertFp;
  final int lastSeen;
  final bool lanReachable;
  final int lanLatencyMs;
  final String bestLanAddr;

  factory DeviceInfo.fromMap(Map<Object?, Object?> map) {
    final rawAddrs = map['lan_addrs'];
    final addrs = <String>[];
    if (rawAddrs is List) {
      for (final item in rawAddrs) {
        if (item is String && item.trim().isNotEmpty) {
          addrs.add(item.trim());
        }
      }
    }
    return DeviceInfo(
      deviceId: (map['device_id'] as String?) ?? '',
      name: (map['name'] as String?) ?? '未命名设备',
      platform: (map['platform'] as String?) ?? 'windows',
      online: (map['online'] as bool?) ?? false,
      lanAddrs: addrs,
      lanCertFp: (map['lan_cert_fp'] as String?) ?? '',
      lastSeen: ((map['last_seen'] as num?) ?? 0).toInt(),
      lanReachable: (map['lan_reachable'] as bool?) ?? false,
      lanLatencyMs: ((map['lan_latency_ms'] as num?) ?? -1).toInt(),
      bestLanAddr: (map['best_lan_addr'] as String?) ?? '',
    );
  }

  String get platformLabel => switch (platform.toLowerCase()) {
        'windows' => 'Windows',
        'macos' => 'macOS',
        'linux' => 'Linux',
        'android' => 'Android',
        'ios' => 'iOS',
        _ => platform,
      };
}

class TransferRecord {
  const TransferRecord({
    required this.id,
    required this.timestamp,
    required this.targetId,
    required this.targetName,
    required this.route,
    required this.fileCount,
    required this.totalBytes,
    required this.primaryKind,
    required this.summary,
    required this.error,
    required this.durationMs,
    this.direction = 'sent',
    this.syncSource = 'share',
    this.textPreview,
    this.savedUri,
  });

  final String id;
  final int timestamp;
  final String targetId;
  final String targetName;
  final String route; // "lan" | "p2p" | "stream" | "offline" | "failed"
  final int fileCount;
  final int totalBytes;
  final String primaryKind; // "image" | "video" | "file" | "text"
  final String summary;
  final String? error;
  final int durationMs;
  final String direction; // "sent" | "received"
  final String syncSource; // "share" | "clipboard"
  final String? textPreview;
  final String? savedUri;

  bool get isReceived => direction == 'received';
  bool get isClipboard => syncSource == 'clipboard';
  bool get isP2P => route == 'p2p';

  String get routeDisplayLabel => switch (route) {
        'lan' => '局域网直连',
        'p2p' => 'P2P 国内直连',
        'stream' => '公网流式',
        'offline' => '离线暂存',
        _ => '失败',
      };

  DateTime get dateTime => DateTime.fromMillisecondsSinceEpoch(timestamp);

  factory TransferRecord.fromMap(Map<Object?, Object?> map) {
    final err = map['error'] as String?;
    final preview = map['text_preview'] as String?;
    final uri = map['saved_uri'] as String?;
    return TransferRecord(
      id: (map['id'] as String?) ?? '',
      timestamp: ((map['timestamp'] as num?) ?? 0).toInt(),
      targetId: (map['target_id'] as String?) ?? '',
      targetName: (map['target_name'] as String?) ?? '目标设备',
      route: (map['route'] as String?) ?? 'failed',
      fileCount: ((map['file_count'] as num?) ?? 1).toInt(),
      totalBytes: ((map['total_bytes'] as num?) ?? 0).toInt(),
      primaryKind: (map['primary_kind'] as String?) ?? 'file',
      summary: (map['summary'] as String?) ?? '',
      error: (err != null && err.isNotEmpty) ? err : null,
      durationMs: ((map['duration_ms'] as num?) ?? 0).toInt(),
      direction: (map['direction'] as String?) ?? 'sent',
      syncSource: (map['sync_source'] as String?) ?? 'share',
      textPreview: (preview != null && preview.isNotEmpty) ? preview : null,
      savedUri: (uri != null && uri.isNotEmpty) ? uri : null,
    );
  }
}

class ReceiverState {
  const ReceiverState({
    required this.running,
    required this.wsConnected,
    required this.lanAddr,
    required this.lanPort,
    this.activeTransfers = 0,
    this.lastError,
  });

  final bool running;
  final bool wsConnected;
  final String lanAddr;
  final int lanPort;
  final int activeTransfers;
  final String? lastError;

  factory ReceiverState.stopped() => const ReceiverState(
        running: false,
        wsConnected: false,
        lanAddr: '',
        lanPort: 0,
        activeTransfers: 0,
      );

  factory ReceiverState.fromMap(Map<Object?, Object?> map) {
    final err = map['last_error'] as String?;
    return ReceiverState(
      running: (map['running'] as bool?) ?? false,
      wsConnected: (map['ws_connected'] as bool?) ?? false,
      lanAddr: (map['lan_addr'] as String?) ?? '',
      lanPort: ((map['lan_port'] as num?) ?? 0).toInt(),
      activeTransfers: ((map['active_transfers'] as num?) ?? 0).toInt(),
      lastError: (err != null && err.isNotEmpty) ? err : null,
    );
  }
}

class ClipboardActionResult {
  const ClipboardActionResult({
    required this.ok,
    required this.direction,
    required this.kind,
    this.mode,
    this.targetName,
    this.textPreview,
    this.savedUri,
    required this.message,
    this.error,
  });

  final bool ok;
  final String direction; // "pull" | "push"
  final String kind; // "text" | "image" | "empty" | "files" | "error"
  final String? mode;
  final String? targetName;
  final String? textPreview;
  final String? savedUri;
  final String message;
  final String? error;

  factory ClipboardActionResult.fromMap(Map<Object?, Object?> map) {
    final err = map['error'] as String?;
    final preview = map['text_preview'] as String?;
    final uri = map['saved_uri'] as String?;
    return ClipboardActionResult(
      ok: (map['ok'] as bool?) ?? false,
      direction: (map['direction'] as String?) ?? 'pull',
      kind: (map['kind'] as String?) ?? 'empty',
      mode: map['mode'] as String?,
      targetName: map['target_name'] as String?,
      textPreview: (preview != null && preview.isNotEmpty) ? preview : null,
      savedUri: (uri != null && uri.isNotEmpty) ? uri : null,
      message: (map['message'] as String?) ?? '',
      error: (err != null && err.isNotEmpty) ? err : null,
    );
  }
}

class ServerBufferConfig {
  const ServerBufferConfig({
    required this.ok,
    required this.maxOfflineMb,
    this.minOfflineMb = 50,
    this.maxOfflineTotalMb = 200,
    this.error,
  });

  final bool ok;
  final int maxOfflineMb;
  final int minOfflineMb;
  final int maxOfflineTotalMb;
  final String? error;

  factory ServerBufferConfig.fromMap(Map<Object?, Object?> map) {
    final err = map['error'] as String?;
    return ServerBufferConfig(
      ok: (map['ok'] as bool?) ?? false,
      maxOfflineMb: ((map['max_offline_mb'] as num?) ?? 50).toInt(),
      minOfflineMb: ((map['min_offline_mb'] as num?) ?? 50).toInt(),
      maxOfflineTotalMb: ((map['max_offline_total_mb'] as num?) ?? 200).toInt(),
      error: (err != null && err.isNotEmpty) ? err : null,
    );
  }
}

class ProbeSummary {
  const ProbeSummary({
    required this.vpsReachable,
    required this.vpsLatencyMs,
    required this.vpsError,
    required this.udpDiscoveredCount,
    required this.devices,
  });

  final bool vpsReachable;
  final int vpsLatencyMs;
  final String? vpsError;
  final int udpDiscoveredCount;
  final List<DeviceInfo> devices;

  factory ProbeSummary.fromMap(Map<Object?, Object?> map) {
    final rawDevices = map['devices'] as List? ?? const [];
    final devices = rawDevices
        .whereType<Map<Object?, Object?>>()
        .map(DeviceInfo.fromMap)
        .toList();
    final err = map['vps_error'] as String?;
    return ProbeSummary(
      vpsReachable: (map['vps_reachable'] as bool?) ?? false,
      vpsLatencyMs: ((map['vps_latency_ms'] as num?) ?? -1).toInt(),
      vpsError: (err != null && err.isNotEmpty) ? err : null,
      udpDiscoveredCount: ((map['udp_discovered_count'] as num?) ?? 0).toInt(),
      devices: devices,
    );
  }
}

class PairingApplyResult {
  const PairingApplyResult({
    required this.ok,
    this.error,
    this.config,
    this.devices = const [],
    this.pairedTargetName = '',
  });

  final bool ok;
  final String? error;
  final AirClipConfig? config;
  final List<DeviceInfo> devices;
  final String pairedTargetName;
}

String formatBytes(int bytes) {
  if (bytes < 1024) return '$bytes B';
  final kb = bytes / 1024.0;
  if (kb < 1024.0) return '${kb.toStringAsFixed(1)} KB';
  final mb = kb / 1024.0;
  if (mb < 1024.0) return '${mb.toStringAsFixed(1)} MB';
  return '${(mb / 1024.0).toStringAsFixed(2)} GB';
}

String formatDuration(int ms) {
  if (ms < 1000) return '${ms}ms';
  final sec = ms / 1000.0;
  if (sec < 60) return '${sec.toStringAsFixed(1)}s';
  final mins = ms ~/ 60000;
  final remSec = (ms % 60000) ~/ 1000;
  return '${mins}m ${remSec}s';
}
