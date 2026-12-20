import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../models/airclip_models.dart';
import '../services/native_bridge.dart';

// Unix seconds represent a last observation, not an exact disconnect event.
String devicePresenceLabel(DeviceInfo peer, {DateTime? now}) {
  if (peer.pullOnline) return '在线';
  final localNow = (now ?? DateTime.now()).toLocal();
  final seconds = peer.lastSeen;
  if (seconds < 946684800 || seconds > localNow.millisecondsSinceEpoch ~/ 1000) {
    return '时间未知';
  }
  final seen = DateTime.fromMillisecondsSinceEpoch(seconds * 1000);
  final year = seen.year == localNow.year ? '' : '${seen.year} 年 ';
  String two(int value) => value.toString().padLeft(2, '0');
  return '最后在线 $year${seen.month} 月 ${seen.day} 日 ${two(seen.hour)}:${two(seen.minute)}';
}

class DevicesPage extends StatefulWidget {
  const DevicesPage({
    super.key,
    this.onRemoved,
    this.onEdited,
    this.onPull,
    this.embedded = false,
  });
  final bool embedded;
  final Future<void> Function(DeviceInfo)? onPull;
  final VoidCallback? onEdited;
  final ValueChanged<String>? onRemoved;
  @override
  State<DevicesPage> createState() => _DevicesState();
}

class _DevicesState extends State<DevicesPage> {
  static const bridge = MethodChannel('com.airclip/native');
  late Future<List<dynamic>?> devices = bridge.invokeListMethod(
    'managedDevices',
  );
  bool _saving = false;

  void _refresh() {
    final next = bridge.invokeListMethod<dynamic>('managedDevices');
    setState(() {
      devices = next;
    });
  }

  Future<void> _remove(Map<Object?, Object?> d, {bool forget = false}) async {
    final peer = DeviceInfo.fromMap(d);
    if (_saving || peer.pullOnline || peer.visible == forget) return;
    final id = peer.deviceId;
    final onRemoved = widget.onRemoved;
    final details = forget
        ? '仅从本机列表删除，不影响服务器和其他设备，保留历史和文件。刷新和同步不会恢复此设备。'
              '可在「快速配对」扫码或粘贴该设备的配对链接重新配对。'
        : '仅从本机名单移除，清除别名、置顶和默认拉取来源，保留历史和文件。'
              '上线后不会自动恢复，可在「其他设备」恢复或重新扫码配对。';
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        scrollable: true,
        title: Text(forget ? '从本机删除设备？' : '移除离线设备？'),
        content: Text('${peer.name}\n设备 ID：$id\n\n$details'),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx, false),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(ctx, true),
            child: Text(forget ? '确认删除' : '确认移除'),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    setState(() => _saving = true);
    try {
      final removed = await bridge.invokeMethod<bool>(
        forget ? 'forgetOtherDevice' : 'removeOfflineDevice',
        {
          'id': id,
          'epoch': peer.pullEpoch,
          'revision': peer.pullRevision,
          if (forget) ...{
            'snapshot': d['snapshot'],
            'lan_cert_fp': peer.lanCertFp,
            'removed': peer.removed,
          },
        },
      );
      if (removed == true) {
        onRemoved?.call(id);
      } else if (mounted) {
        ScaffoldMessenger.of(context).showSnackBar(
          SnackBar(
            content: Text(
              forget
                  ? '未删除。请确认设备仍离线、传输已结束，再刷新列表重试'
                  : '设备已上线或列表已变化，未移除',
            ),
          ),
        );
      }
    } on PlatformException {
      if (!mounted) return;
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(const SnackBar(content: Text('无法保存设备变更，请刷新后重试')));
    } finally {
      if (mounted) {
        _saving = false;
        _refresh();
      }
    }
  }

  Future<void> _save(DeviceInfo peer, {String? alias, bool? keep}) async {
    if (_saving) return;
    final onEdited = widget.onEdited;
    setState(() => _saving = true);
    try {
      final method = alias != null
          ? 'editDevice'
          : peer.removed
          ? 'restoreDevice'
          : 'addDevice';
      final saved = await bridge.invokeMethod<bool>(method, {
        'id': peer.deviceId,
        'epoch': peer.pullEpoch,
        'revision': peer.pullRevision,
        'lan_cert_fp': peer.lanCertFp,
        if (alias != null) 'alias': alias,
        if (keep != null) 'keep': keep,
      });
      if (saved == true) {
        onEdited?.call();
      } else if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(const SnackBar(content: Text('设备列表已变化，请重新选择')));
      }
    } on PlatformException {
      if (mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(const SnackBar(content: Text('无法保存设备变更，请刷新后重试')));
      }
    } finally {
      if (mounted) {
        _saving = false;
        _refresh();
      }
    }
  }

  Future<void> edit(Map d) async {
    var alias = d['alias'] as String? ?? '';
    var keep = d['keep'] == true;
    final peer = DeviceInfo.fromMap(d.cast<Object?, Object?>());
    if (!peer.visible) return;
    final blocked = peer.pullBlocked;
    final action = await showDialog<String>(
      context: context,
      builder: (ctx) => StatefulBuilder(
        builder: (ctx, update) => AlertDialog(
          scrollable: true,
          title: Text(d['name']),
          content: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              TextFormField(
                initialValue: alias,
                maxLength: 48,
                decoration: const InputDecoration(
                  labelText: '本机别名',
                  hintText: '留空跟随设备名称',
                ),
                onChanged: (v) => alias = v,
              ),
              SwitchListTile(
                contentPadding: EdgeInsets.zero,
                title: const Text('离线时仍可选'),
                subtitle: const Text('关闭后取消该设备的置顶和默认拉取来源设置'),
                value: keep,
                onChanged: (v) => update(() => keep = v),
              ),
              const Divider(),
              Text('ID：${peer.deviceId}'),
              if (blocked != null) Text(blocked),
              if (widget.onPull != null)
                ListTile(
                  contentPadding: EdgeInsets.zero,
                  leading: const Icon(Icons.download_rounded),
                  title: const Text('从此设备拉取剪贴板'),
                  enabled: blocked == null,
                  onTap: blocked == null
                      ? () => Navigator.pop(ctx, 'pull')
                      : null,
                ),
              ListTile(
                contentPadding: EdgeInsets.zero,
                leading: Icon(
                  peer.defaultPullSource
                      ? Icons.star_rounded
                      : Icons.star_outline_rounded,
                ),
                title: Text(peer.defaultPullSource ? '取消默认拉取来源' : '设为默认拉取来源'),
                subtitle: !peer.canDefaultPull && blocked == null
                    ? const Text('请先开启「离线时仍可选」')
                    : null,
                onTap:
                    peer.defaultPullSource ||
                        blocked == null && peer.canDefaultPull
                    ? () => Navigator.pop(ctx, 'default')
                    : null,
              ),
            ],
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(ctx),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () => Navigator.pop(ctx, 'save'),
              child: const Text('保存'),
            ),
          ],
        ),
      ),
    );
    if (action == null || !mounted) return;
    if (action != 'save') {
      setState(() => _saving = true);
      try {
        if (action == 'pull') {
          await widget.onPull?.call(peer);
        } else {
          final saved = await NativeBridge.setDefaultPullSource(
            peer,
            !peer.defaultPullSource,
          );
          if (!saved) throw StateError('changed');
          widget.onEdited?.call();
        }
      } catch (_) {
        if (mounted) {
          ScaffoldMessenger.of(
            context,
          ).showSnackBar(const SnackBar(content: Text('无法更新来源，请刷新设备后重试')));
        }
      } finally {
        if (mounted) {
          _saving = false;
          _refresh();
        }
      }
      return;
    }
    await _save(peer, alias: alias, keep: keep);
  }

  @override
  Widget build(BuildContext context) {
    final refresh = IconButton(
      tooltip: '刷新列表',
      onPressed: _saving ? null : _refresh,
      icon: const Icon(Icons.refresh_rounded),
    );
    final content = FutureBuilder<List<dynamic>?>(
      future: devices,
      builder: (context, s) {
        if (s.connectionState == ConnectionState.waiting) {
          return const Center(child: CircularProgressIndicator());
        }
        if (s.hasError) return const Center(child: Text('设备列表读取失败，请刷新'));
        final list = s.data ?? [];
        if (list.isEmpty) return const Center(child: Text('暂无设备'));
        final added = <Widget>[];
        final others = <Widget>[];
        for (final d in list.whereType<Map<Object?, Object?>>()) {
          final peer = DeviceInfo.fromMap(d);
          final id = peer.deviceId;
          final status = devicePresenceLabel(peer);
          if (!peer.visible) {
            others.add(
              ListTile(
                key: ValueKey(id),
                title: Text(peer.name),
                subtitle: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      '${peer.platformLabel} · $status${peer.removed ? ' · 已移除' : ''}\nID：$id',
                    ),
                    Wrap(
                      spacing: 8,
                      children: [
                        TextButton(
                          onPressed: _saving ? null : () => _save(peer),
                          child: Text(peer.removed ? '恢复' : '添加'),
                        ),
                        if (!peer.pullOnline)
                          TextButton.icon(
                            onPressed: _saving
                                ? null
                                : () => _remove(d, forget: true),
                            icon: const Icon(Icons.delete_outline),
                            label: const Text('删除'),
                          ),
                      ],
                    ),
                  ],
                ),
                isThreeLine: true,
              ),
            );
            continue;
          }
          added.add(
            ListTile(
              key: ValueKey(id),
              title: Text(peer.name),
              subtitle: Text(
                '${peer.platformLabel} · $status${d['keep'] == true ? ' · 离线可选' : ''}'
                '${peer.defaultPullSource ? ' · 默认拉取来源' : ''}\nID：$id',
              ),
              isThreeLine: true,
              trailing: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  IconButton(
                    tooltip: '编辑设备',
                    icon: const Icon(Icons.edit_outlined),
                    onPressed: _saving ? null : () => edit(d),
                  ),
                  if (!peer.pullOnline)
                    IconButton(
                      tooltip: '移除离线设备',
                      icon: const Icon(Icons.delete_outline),
                      onPressed: _saving ? null : () => _remove(d),
                    ),
                ],
              ),
              onTap: _saving ? null : () => edit(d),
            ),
          );
        }
        final rows = <Widget>[
          ...added,
          if (others.isNotEmpty) ...[
            if (added.isNotEmpty) const Divider(),
            const ListTile(
              title: Text('其他设备'),
              subtitle: Text('请核对完整 ID 后添加或恢复。离线设备可仅从本机删除。'),
            ),
            ...others,
          ],
        ];
        return widget.embedded
            ? Column(children: rows)
            : ListView(children: rows);
      },
    );
    if (widget.embedded) {
      return Column(
        children: [
          ListTile(
            title: const Text('设备管理'),
            subtitle: const Text('点击设备编辑别名或设置默认拉取来源'),
            trailing: refresh,
          ),
          content,
        ],
      );
    }
    return Scaffold(
      appBar: AppBar(title: const Text('设备管理'), actions: [refresh]),
      body: content,
    );
  }
}
