import 'dart:async';

import 'package:flutter/material.dart';

import '../models/airclip_models.dart';
import '../services/native_bridge.dart';

// Keep offline peers, preserve the native order except for the pinned ID, and
// freeze the list for this interaction. Never map a tap back through an index.
List<DeviceInfo> targetPeers(AirClipConfig config, List<DeviceInfo> devices) {
  final byId = <String, DeviceInfo>{};
  for (final peer in devices) {
    final id = peer.deviceId;
    if (id.trim().isEmpty || id != id.trim() || id == config.deviceId) continue;
    byId[id] = peer;
  }
  final pinned = byId.remove(config.defaultTargetId);
  return [if (pinned != null) pinned, ...byId.values];
}

String _connectionLabel(DeviceInfo peer) {
  if (peer.lanReachable) return '在线';
  if (peer.lanProbeFailed) {
    return peer.online ? '在线 · 局域网探测失败' : '局域网探测失败';
  }
  return peer.online ? '在线' : '离线';
}

DeviceInfo? automaticPullSource(List<DeviceInfo> peers) =>
    peers.where((peer) => peer.defaultPullSource).firstOrNull ??
    (peers.length == 1 ? peers.single : null);

Future<({DeviceInfo peer, bool remember})?> showPullPicker(
  BuildContext context,
  List<DeviceInfo> peers, {
  String? failure,
}) => showModalBottomSheet<({DeviceInfo peer, bool remember})>(
  context: context,
  useSafeArea: true,
  isScrollControlled: true,
  showDragHandle: true,
  builder: (_) => _PullPicker(peers, failure),
);

class _PullPicker extends StatefulWidget {
  const _PullPicker(this.peers, this.failure);
  final List<DeviceInfo> peers;
  final String? failure;

  @override
  State<_PullPicker> createState() => _PullPickerState();
}

class _PullPickerState extends State<_PullPicker> {
  bool remember = false;
  bool reading = false;
  bool submitted = false;
  late List<DeviceInfo> latest = widget.peers;
  late final Timer timer;

  @override
  void initState() {
    super.initState();
    // Only update row status. Recovery never dispatches a request or changes row order.
    timer = Timer.periodic(const Duration(seconds: 2), (_) async {
      if (reading || submitted) return;
      reading = true;
      try {
        final rows = await NativeBridge.getCachedDevices();
        if (mounted) setState(() => latest = rows);
      } on Exception {
        // Dispatch also verifies the complete binding in the native layer.
      } finally {
        reading = false;
      }
    });
  }

  @override
  void dispose() {
    timer.cancel();
    super.dispose();
  }

  Widget row(DeviceInfo original) {
    final current = latest.where(original.samePullIdentity).firstOrNull;
    final peer = current ?? original;
    final blocked = current == null ? '设备已变更，请重新选择'
        : peer.pullBlocked ?? (remember && !peer.canDefaultPull ? '请先开启「离线时仍可选」' : null);
    return ListTile(
      key: ValueKey('target:${peer.deviceId}'),
      enabled: blocked == null,
      leading: Icon(peer.defaultPullSource ? Icons.star_rounded : Icons.devices_rounded),
      title: Text(original.name),
      subtitle: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        mainAxisSize: MainAxisSize.min,
        children: [
          Text('${peer.platformLabel} · ${_connectionLabel(peer)}'
              '${peer.defaultPullSource ? ' · 默认拉取来源' : ''}\nID：${peer.deviceId}'),
          if (blocked != null) Text(blocked)
          else if (peer.clipboardPullSupported == null) const Text('拉取能力未知'),
        ],
      ),
      onTap: blocked != null ? null : () {
        if (submitted || ModalRoute.of(context)?.isCurrent != true) return;
        submitted = true;
        Navigator.pop(context, (peer: peer, remember: remember));
      },
    );
  }

  @override
  Widget build(BuildContext context) => SafeArea(
    top: false,
    child: Column(mainAxisSize: MainAxisSize.min, children: [
      Text('选择剪贴板来源', style: Theme.of(context).textTheme.titleLarge),
      if (widget.failure != null)
        Text(widget.failure!, style: TextStyle(color: Theme.of(context).colorScheme.error)),
      CheckboxListTile(
        title: const Text('本次选择设置为默认拉取来源'),
        value: remember,
        controlAffinity: ListTileControlAffinity.leading,
        onChanged: (value) => setState(() => remember = value == true),
      ),
      Flexible(child: ListView(shrinkWrap: true, children: widget.peers.map(row).toList())),
      TextButton(onPressed: () => Navigator.pop(context), child: const Text('取消')),
    ]),
  );
}

Future<String?> showTargetPicker(
  BuildContext context, {
  required List<DeviceInfo> peers,
  required String pinnedId,
  required String title,
  bool settings = false,
}) => showModalBottomSheet<String>(
  context: context,
  useSafeArea: true,
  isScrollControlled: true,
  showDragHandle: true,
  builder: (ctx) => SafeArea(
    top: false,
    child: Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        Text(title, style: Theme.of(ctx).textTheme.titleLarge),
        if (settings)
          const Text('置顶只影响排序，多台设备发送时每次都要选择')
        else if (peers.length == 1)
          const Text('原置顶设备已移除，请确认本次设备'),
        Flexible(
          child: ListView(
            shrinkWrap: true,
            children: [
              for (final peer in peers)
                _deviceRow(ctx, peer, peer.deviceId == pinnedId),
              if (settings && pinnedId.isNotEmpty)
                ListTile(
                  leading: const Icon(Icons.push_pin_outlined),
                  title: const Text('取消置顶'),
                  onTap: () => Navigator.pop(ctx, ''),
                ),
              if (peers.isEmpty) const Center(child: Text('暂无设备，请先探测或配对')),
            ],
          ),
        ),
        TextButton(onPressed: () => Navigator.pop(ctx), child: const Text('取消')),
      ],
    ),
  ),
);

Widget _deviceRow(BuildContext context, DeviceInfo peer, bool pinned) {
  return ListTile(
    key: ValueKey('target:${peer.deviceId}'),
    leading: Icon(pinned ? Icons.push_pin_rounded : Icons.devices_rounded),
    title: Text(peer.name),
    subtitle: Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      mainAxisSize: MainAxisSize.min,
      children: [
        Text(
          '${peer.platformLabel} · ${_connectionLabel(peer)}'
          '${pinned ? ' · 已置顶' : ''}\nID：${peer.deviceId}',
        ),
      ],
    ),
    onTap: () => Navigator.pop(context, peer.deviceId),
  );
}
