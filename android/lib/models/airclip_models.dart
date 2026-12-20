import 'package:flutter/material.dart';

class AirClipConfig {
  const AirClipConfig({
    required this.deviceId,
    required this.deviceName,
    required this.serverUrl,
    this.serverUrlValid,
    this.connectionEpoch,
    required this.token,
    required this.manualLanAddr,
    required this.defaultTargetId,
    this.needsTargetSelection = false,
    required this.lanProbeTimeoutMs,
    required this.excludeFromRecents,
    required this.themeMode,
    required this.seedColorValue,
    this.autoSyncClipboardOnResume = true,
    this.receiverAutoSleepMinutes = 0,
    this.clipboardSyncEnabled = false,
    this.relayMaxThreads = 6,
    this.allowLan = true,
    this.allowVps = true,
  });

  final String deviceId;
  final String deviceName;
  final String serverUrl;
  final bool? serverUrlValid;
  final int? connectionEpoch;
  final String token;
  final String manualLanAddr;
  // Legacy wire key: only a sorting preference, never a dispatch fallback.
  final String defaultTargetId;
  final bool needsTargetSelection;
  final int lanProbeTimeoutMs;
  final bool excludeFromRecents;
  final ThemeMode themeMode;
  final int seedColorValue;
  final bool autoSyncClipboardOnResume;
  final int receiverAutoSleepMinutes;
  final bool clipboardSyncEnabled;
  final int relayMaxThreads;
  final bool allowLan;
  final bool allowVps;

  bool get isConfigured => token.trim().isNotEmpty;

  bool get hasServerUrl {
    // Android validates the saved value with the transport's own parser.
    // Older bridges may omit the verdict.
    if (serverUrl.trim().isEmpty) return false;
    if (serverUrlValid != null) return serverUrlValid!;
    final uri = Uri.tryParse(serverUrl.trim());
    return uri != null && (uri.scheme == 'http' || uri.scheme == 'https') &&
        uri.host.isNotEmpty && !uri.authority.contains('@') &&
        !uri.hasQuery && !uri.hasFragment && uri.port > 0 && uri.port <= 65535;
  }

  bool get invalidServerUrl => serverUrl.trim().isNotEmpty && !hasServerUrl;

  bool get effectiveVpsEnabled => allowVps && hasServerUrl;

  bool get isPureLanMode => isConfigured && (!hasServerUrl || !allowVps);

  bool get isForceVpsMode => !allowLan && effectiveVpsEnabled;

  String get routePolicyLabel {
    if (!allowLan && !effectiveVpsEnabled) return '无可用通道';
    if (!allowLan && effectiveVpsEnabled) return '强制公网 VPS';
    if (allowLan && !effectiveVpsEnabled) return '强制局域网直连';
    if (allowLan && effectiveVpsEnabled) return '优先局域网 · 候选 VPS';
    return '强制局域网直连';
  }

  Color get seedColor => Color(seedColorValue);

  factory AirClipConfig.empty() => const AirClipConfig(
    deviceId: '',
    deviceName: 'Android',
    serverUrl: '',
    token: '',
    manualLanAddr: '',
    defaultTargetId: '',
    lanProbeTimeoutMs: 300,
    excludeFromRecents: false,
    themeMode: ThemeMode.system,
    seedColorValue: 0xFF4F6BED,
    autoSyncClipboardOnResume: true,
    receiverAutoSleepMinutes: 0,
    clipboardSyncEnabled: false,
    relayMaxThreads: 6,
    allowLan: true,
    allowVps: true,
  );

  factory AirClipConfig.fromMap(Map<Object?, Object?> map) {
    final modeStr = (map['theme_mode'] as String?) ?? 'system';
    final themeMode = switch (modeStr) {
      'light' => ThemeMode.light,
      'dark' => ThemeMode.dark,
      _ => ThemeMode.system,
    };
    final sleepRaw = ((map['receiver_auto_sleep_minutes'] as num?) ?? 0)
        .toInt();
    final sleepMins = (sleepRaw == 0 || sleepRaw == 15 || sleepRaw == 30)
        ? sleepRaw
        : 0;
    final threadsRaw = ((map['relay_max_threads'] as num?) ?? 6).toInt();
    final relayThreads = threadsRaw.clamp(1, 12);
    return AirClipConfig(
      deviceId: (map['device_id'] as String?) ?? '',
      deviceName: (map['device_name'] as String?) ?? 'Android',
      serverUrl: (map['server_url'] as String?) ?? '',
      serverUrlValid: map['server_url_valid'] as bool?,
      connectionEpoch: (map['connection_epoch'] as num?)?.toInt(),
      token: (map['token'] as String?) ?? '',
      manualLanAddr: (map['manual_lan_addr'] as String?) ?? '',
      defaultTargetId: (map['default_target_id'] as String?) ?? '',
      needsTargetSelection: map['needs_target_selection'] == true,
      lanProbeTimeoutMs: ((map['lan_probe_timeout_ms'] as num?) ?? 300).toInt(),
      excludeFromRecents: (map['exclude_from_recents'] as bool?) ?? false,
      themeMode: themeMode,
      seedColorValue: ((map['seed_color'] as num?) ?? 0xFF4F6BED).toInt(),
      autoSyncClipboardOnResume:
          (map['auto_sync_clipboard_on_resume'] as bool?) ?? true,
      receiverAutoSleepMinutes: sleepMins,
      clipboardSyncEnabled: (map['clipboard_sync_enabled'] as bool?) ?? false,
      relayMaxThreads: relayThreads,
      allowLan: (map['allow_lan'] as bool?) ?? true,
      allowVps: (map['allow_vps'] as bool?) ?? true,
    );
  }

  AirClipConfig copyWith({
    String? deviceId,
    String? deviceName,
    String? serverUrl,
    String? token,
    String? manualLanAddr,
    String? defaultTargetId,
    bool? needsTargetSelection,
    int? lanProbeTimeoutMs,
    bool? excludeFromRecents,
    ThemeMode? themeMode,
    int? seedColorValue,
    bool? autoSyncClipboardOnResume,
    int? receiverAutoSleepMinutes,
    bool? clipboardSyncEnabled,
    int? relayMaxThreads,
    bool? allowLan,
    bool? allowVps,
  }) {
    return AirClipConfig(
      deviceId: deviceId ?? this.deviceId,
      deviceName: deviceName ?? this.deviceName,
      serverUrl: serverUrl ?? this.serverUrl,
      serverUrlValid: serverUrl == null || serverUrl == this.serverUrl ? serverUrlValid : null,
      connectionEpoch: connectionEpoch,
      token: token ?? this.token,
      manualLanAddr: manualLanAddr ?? this.manualLanAddr,
      defaultTargetId: defaultTargetId ?? this.defaultTargetId,
      needsTargetSelection: needsTargetSelection ?? this.needsTargetSelection,
      lanProbeTimeoutMs: lanProbeTimeoutMs ?? this.lanProbeTimeoutMs,
      excludeFromRecents: excludeFromRecents ?? this.excludeFromRecents,
      themeMode: themeMode ?? this.themeMode,
      seedColorValue: seedColorValue ?? this.seedColorValue,
      autoSyncClipboardOnResume:
          autoSyncClipboardOnResume ?? this.autoSyncClipboardOnResume,
      receiverAutoSleepMinutes:
          receiverAutoSleepMinutes ?? this.receiverAutoSleepMinutes,
      clipboardSyncEnabled: clipboardSyncEnabled ?? this.clipboardSyncEnabled,
      relayMaxThreads: relayMaxThreads ?? this.relayMaxThreads,
      allowLan: allowLan ?? this.allowLan,
      allowVps: allowVps ?? this.allowVps,
    );
  }

  static String themeModeToWire(ThemeMode mode) => switch (mode) {
    ThemeMode.light => 'light',
    ThemeMode.dark => 'dark',
    ThemeMode.system => 'system',
  };

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is AirClipConfig &&
          deviceId == other.deviceId &&
          deviceName == other.deviceName &&
          serverUrl == other.serverUrl &&
          serverUrlValid == other.serverUrlValid &&
          connectionEpoch == other.connectionEpoch &&
          token == other.token &&
          manualLanAddr == other.manualLanAddr &&
          defaultTargetId == other.defaultTargetId &&
          needsTargetSelection == other.needsTargetSelection &&
          lanProbeTimeoutMs == other.lanProbeTimeoutMs &&
          excludeFromRecents == other.excludeFromRecents &&
          themeMode == other.themeMode &&
          seedColorValue == other.seedColorValue &&
          autoSyncClipboardOnResume == other.autoSyncClipboardOnResume &&
          receiverAutoSleepMinutes == other.receiverAutoSleepMinutes &&
          clipboardSyncEnabled == other.clipboardSyncEnabled &&
          relayMaxThreads == other.relayMaxThreads &&
          allowLan == other.allowLan &&
          allowVps == other.allowVps;

  @override
  int get hashCode => Object.hash(
    deviceId,
    deviceName,
    serverUrl,
    serverUrlValid,
    connectionEpoch,
    token,
    manualLanAddr,
    defaultTargetId,
    needsTargetSelection,
    lanProbeTimeoutMs,
    excludeFromRecents,
    themeMode,
    seedColorValue,
    autoSyncClipboardOnResume,
    receiverAutoSleepMinutes,
    clipboardSyncEnabled,
    relayMaxThreads,
    allowLan,
    allowVps,
  );
}

class DeviceInfo {
  const DeviceInfo({
    required this.deviceId,
    required this.name,
    required this.platform,
    required this.online,
    this.publicOnline,
    required this.lanAddrs,
    required this.lanCertFp,
    required this.lastSeen,
    required this.lanReachable,
    required this.lanLatencyMs,
    required this.bestLanAddr,
    this.clipboardPullSupported,
    this.defaultPullSource = false,
    this.canDefaultPull = true,
    this.pullRestriction,
    this.pullEpoch,
    this.pullRevision,
    this.lanProbeFailed = false,
    this.visible = true,
    this.removed = false,
  });

  final String deviceId;
  final String name;
  final String platform;
  final bool online;
  // Only explicit roster evidence, independent of LAN discovery or cache membership.
  final bool? publicOnline;
  final List<String> lanAddrs;
  final String lanCertFp;
  final int lastSeen;
  final bool lanReachable;
  final int lanLatencyMs;
  final String bestLanAddr;
  // Capability as a source only. Missing or malformed evidence stays unknown.
  final bool? clipboardPullSupported;
  final bool defaultPullSource;
  final bool canDefaultPull;
  final String? pullRestriction;
  final int? pullEpoch;
  final int? pullRevision;
  String? get pullBlocked => clipboardPullSupported == false
      ? '当前版本不支持拉取'
      : pullRestriction;
  bool get pullOnline => online || lanReachable;
  bool samePullIdentity(DeviceInfo peer) => deviceId == peer.deviceId &&
      lanCertFp == peer.lanCertFp && pullEpoch == peer.pullEpoch &&
      pullRevision == peer.pullRevision;
  final bool lanProbeFailed;
  final bool visible;
  final bool removed;

  // Native owns membership. Never infer it from the current online bit or a display name.
  static List<DeviceInfo> visibleList(Iterable<Object?> rows) => rows
      .whereType<Map<Object?, Object?>>()
      .map(DeviceInfo.fromMap)
      .where((peer) => peer.visible && !peer.removed)
      .toList();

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
      name: switch (map['alias']) {
        String alias when alias.trim().isNotEmpty => alias.trim(),
        _ => (map['name'] as String?) ?? '未命名设备',
      },
      platform: (map['platform'] as String?) ?? 'windows',
      online: (map['online'] as bool?) ?? false,
      publicOnline: map['public_online'] is bool ? map['public_online'] as bool : null,
      lanAddrs: addrs,
      lanCertFp: (map['lan_cert_fp'] as String?) ?? '',
      lastSeen: switch (map['last_seen']) {
        int seconds => seconds,
        _ => 0,
      },
      lanReachable: map['lan_reachable'] == true,
      lanLatencyMs: ((map['lan_latency_ms'] as num?) ?? -1).toInt(),
      bestLanAddr: (map['best_lan_addr'] as String?)?.trim() ?? '',
      defaultPullSource: map['default_pull_source'] == true,
      canDefaultPull: map['can_default_pull'] != false,
      pullRestriction: map['pull_restriction'] as String?,
      pullEpoch: (map['epoch'] as num?)?.toInt(),
      pullRevision: (map['revision'] as num?)?.toInt(),
      clipboardPullSupported: switch (map['clipboard_pull_supported']) {
        bool value => value,
        _ => null,
      },
      lanProbeFailed: map['lan_probe_failed'] == true,
      visible: map['visible'] != false && map['pull_visible'] != false && map['removed'] != true,
      removed: map['removed'] == true,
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
    this.historyId = '',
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
    this.hasFullText = false,
    this.savedUri,
    this.fallback,
  });

  final String id;
  final String historyId;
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
  final bool hasFullText;
  final String? savedUri;
  final String? fallback;

  bool get isReceived => direction == 'received';
  bool get isClipboard => syncSource == 'clipboard';
  bool get isP2P => route == 'p2p';

  String get routeDisplayLabel => switch (route) {
    'lan' => '局域网直连',
    'p2p' => 'P2P 国内直连',
    'stream' => '公网流式',
    'offline' => '离线暂存',
    'failed' => '失败',
    _ => error == null ? '已完成' : '失败',
  };

  DateTime get dateTime => DateTime.fromMillisecondsSinceEpoch(timestamp);

  factory TransferRecord.fromMap(Map<Object?, Object?> map) {
    final err = map['error'] as String?;
    final preview = map['text_preview'] as String?;
    final uri = map['saved_uri'] as String?;
    return TransferRecord(
      id: (map['id'] as String?) ?? '',
      historyId: (map['history_id'] as String?) ?? '',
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
      hasFullText: map['has_full_text'] == true,
      fallback: map['fallback'] as String?,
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

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is ReceiverState &&
          running == other.running &&
          wsConnected == other.wsConnected &&
          lanAddr == other.lanAddr &&
          lanPort == other.lanPort &&
          activeTransfers == other.activeTransfers &&
          lastError == other.lastError;

  @override
  int get hashCode => Object.hash(
    running,
    wsConnected,
    lanAddr,
    lanPort,
    activeTransfers,
    lastError,
  );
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
  final String kind; // "text" | "image" | "empty" | "file" | "files" | "wan_choice" | "error"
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
    this.ttlSeconds = 86400,
    this.maxOfflineTotalMb = 200,
    this.error,
  });

  final bool ok;
  final int maxOfflineMb;
  final int minOfflineMb;
  final int ttlSeconds;
  final int maxOfflineTotalMb;
  final String? error;

  factory ServerBufferConfig.fromMap(Map<Object?, Object?> map) {
    final err = map['error'] as String?;
    return ServerBufferConfig(
      ok: (map['ok'] as bool?) ?? false,
      maxOfflineMb: ((map['max_offline_mb'] as num?) ?? 50).toInt(),
      ttlSeconds: (map['offline_ttl_seconds'] as num?)?.toInt() ?? 86400,
      minOfflineMb: ((map['min_offline_mb'] as num?) ?? 50).toInt(),
      maxOfflineTotalMb: ((map['max_offline_total_mb'] as num?) ?? 200).toInt(),
      error: (err != null && err.isNotEmpty) ? err : null,
    );
  }

  @override
  bool operator ==(Object other) =>
      identical(this, other) ||
      other is ServerBufferConfig &&
          ok == other.ok &&
          ttlSeconds == other.ttlSeconds &&
          maxOfflineMb == other.maxOfflineMb &&
          minOfflineMb == other.minOfflineMb &&
          maxOfflineTotalMb == other.maxOfflineTotalMb &&
          error == other.error;

  @override
  int get hashCode => Object.hash(
    ok,
    ttlSeconds,
    maxOfflineMb,
    minOfflineMb,
    maxOfflineTotalMb,
    error,
  );
}

class BootstrapState {
  const BootstrapState({
    required this.config,
    required this.devices,
    required this.history,
    required this.hasNotificationPermission,
    required this.receiverState,
    this.activeTransferProgress,
    this.pendingInstallPrompt,
    this.pendingPairingUri,
  });

  final AirClipConfig config;
  final List<DeviceInfo> devices;
  final List<TransferRecord> history;
  final bool hasNotificationPermission;
  final ReceiverState receiverState;
  final TransferProgress? activeTransferProgress;
  final Map<Object?, Object?>? pendingInstallPrompt;
  final String? pendingPairingUri;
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

  String get probeMessage {
    final online = devices.where((d) =>
        d.lanReachable || (vpsReachable && d.publicOnline == true)).length;
    final server = vpsReachable ? '服务器可达' : vpsError;
    return [if (server != null) server, '可见 ${devices.length} 台', '在线 $online 台'].join(' · ');
  }

  factory ProbeSummary.fromMap(Map<Object?, Object?> map) {
    final rawDevices = map['devices'] as List? ?? const [];
    final devices = DeviceInfo.visibleList(rawDevices);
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

class TransferProgress {
  const TransferProgress({
    required this.active,
    required this.transferId,
    required this.direction,
    required this.filename,
    required this.fileIndex,
    required this.fileTotal,
    required this.bytesDone,
    required this.bytesTotal,
    required this.speedBps,
    required this.route,
    required this.peerName,
    this.completed = false,
    this.error,
  });

  final bool active;
  final String transferId;
  final String direction; // "sending" | "receiving"
  final String filename;
  final int fileIndex; // 1-based
  final int fileTotal;
  final int bytesDone;
  final int bytesTotal; // <= 0 if unknown
  final int speedBps;
  final String route; // "lan" | "p2p" | "stream" | "offline" | ""
  final String peerName;
  final bool completed;
  final String? error;

  bool get isSending => direction == 'sending';
  bool get hasKnownTotal => bytesTotal > 0;
  double? get fraction =>
      hasKnownTotal ? (bytesDone / bytesTotal).clamp(0.0, 1.0) : null;

  factory TransferProgress.fromMap(Map<Object?, Object?> map) {
    final err = map['error'] as String?;
    return TransferProgress(
      active: (map['active'] as bool?) ?? false,
      transferId: (map['transfer_id'] as String?) ?? '',
      direction: (map['direction'] as String?) ?? 'sending',
      filename: (map['filename'] as String?) ?? '',
      fileIndex: ((map['file_index'] as num?) ?? 1).toInt(),
      fileTotal: ((map['file_total'] as num?) ?? 1).toInt(),
      bytesDone: ((map['bytes_done'] as num?) ?? 0).toInt(),
      bytesTotal: ((map['bytes_total'] as num?) ?? -1).toInt(),
      speedBps: ((map['speed_bps'] as num?) ?? 0).toInt(),
      route: (map['route'] as String?) ?? '',
      peerName: (map['peer_name'] as String?) ?? '',
      completed: (map['completed'] as bool?) ?? false,
      error: (err != null && err.isNotEmpty) ? err : null,
    );
  }
}

class MediaBucketInfo {
  const MediaBucketInfo({
    required this.id,
    required this.name,
    required this.count,
    required this.coverId,
    required this.coverKind,
  });

  final String id; // "__all__" or MediaStore bucket_id
  final String name;
  final int count;
  final int coverId;
  final String coverKind; // "image" | "video"

  factory MediaBucketInfo.fromMap(Map<Object?, Object?> map) {
    return MediaBucketInfo(
      id: (map['id'] as String?) ?? '__all__',
      name: (map['name'] as String?) ?? '全部',
      count: ((map['count'] as num?) ?? 0).toInt(),
      coverId: ((map['cover_id'] as num?) ?? 0).toInt(),
      coverKind: (map['cover_kind'] as String?) ?? 'image',
    );
  }
}

class MediaItemInfo {
  const MediaItemInfo({
    required this.id,
    required this.uri,
    required this.kind,
    required this.mimeType,
    required this.displayName,
    required this.size,
    required this.durationMs,
    required this.dateModified,
    required this.bucketId,
    required this.bucketName,
  });

  final int id;
  final String uri;
  final String kind; // "image" | "video"
  final String mimeType;
  final String displayName;
  final int size;
  final int durationMs;
  final int dateModified;
  final String bucketId;
  final String bucketName;

  bool get isVideo => kind == 'video';

  factory MediaItemInfo.fromMap(Map<Object?, Object?> map) {
    return MediaItemInfo(
      id: ((map['id'] as num?) ?? 0).toInt(),
      uri: (map['uri'] as String?) ?? '',
      kind: (map['kind'] as String?) ?? 'image',
      mimeType: (map['mime_type'] as String?) ?? '',
      displayName: (map['display_name'] as String?) ?? '',
      size: ((map['size'] as num?) ?? 0).toInt(),
      durationMs: ((map['duration_ms'] as num?) ?? 0).toInt(),
      dateModified: ((map['date_modified'] as num?) ?? 0).toInt(),
      bucketId: (map['bucket_id'] as String?) ?? '',
      bucketName: (map['bucket_name'] as String?) ?? '',
    );
  }
}

String formatSpeedBps(int bps) {
  if (bps <= 0) return '';
  if (bps < 1024) return '$bps B/s';
  final kb = bps / 1024.0;
  if (kb < 1024.0) return '${kb.toStringAsFixed(1)} KB/s';
  final mb = kb / 1024.0;
  return '${mb.toStringAsFixed(mb >= 100 ? 0 : 1)} MB/s';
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
