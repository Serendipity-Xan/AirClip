import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../models/airclip_models.dart';
import '../services/native_bridge.dart';

class DevicesPage extends StatefulWidget {
  const DevicesPage({super.key, this.onRemoved, this.onEdited, this.onPull});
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

  Future<void> _remove(Map d) async {
    final id = d['device_id'] as String;
    final onRemoved = widget.onRemoved;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        scrollable: true,
        title: const Text('移除离线设备？'),
        content: Text(
          '${d['name']}\n设备 ID：$id\n\n'
          '移除本机记录、别名、置顶和默认拉取来源设置，保留历史和文件。重新上线或配对后，设备可再次出现。',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx, false),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(ctx, true),
            child: const Text('确认移除'),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;
    setState(() => _saving = true);
    try {
      final removed = await bridge.invokeMethod<bool>('removeOfflineDevice', {
        'id': id,
        'epoch': d['epoch'],
        'revision': d['revision'],
      });
      if (removed == true) {
        onRemoved?.call(id);
      } else if (mounted) {
        ScaffoldMessenger.of(context).showSnackBar(
          const SnackBar(content: Text('设备已上线或列表已变化，未移除')),
        );
      }
    } on PlatformException {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        const SnackBar(content: Text('无法保存设备变更，请刷新后重试')),
      );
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
    final blocked = d['pull_visible'] == false ? '已隐藏，请先开启「离线时仍可选」' : peer.pullBlocked;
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
                  onTap: blocked == null ? () => Navigator.pop(ctx, 'pull') : null,
                ),
              ListTile(
                contentPadding: EdgeInsets.zero,
                leading: Icon(peer.defaultPullSource ? Icons.star_rounded : Icons.star_outline_rounded),
                title: Text(peer.defaultPullSource ? '取消默认拉取来源' : '设为默认拉取来源'),
                subtitle: !peer.canDefaultPull && blocked == null ? const Text('请先开启「离线时仍可选」') : null,
                onTap: peer.defaultPullSource || blocked == null && peer.canDefaultPull
                    ? () => Navigator.pop(ctx, 'default') : null,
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
          final saved = await NativeBridge.setDefaultPullSource(peer, !peer.defaultPullSource);
          if (!saved) throw StateError('changed');
          widget.onEdited?.call();
        }
      } catch (_) {
        if (mounted) {
          ScaffoldMessenger.of(context).showSnackBar(
            const SnackBar(content: Text('无法更新来源，请刷新设备后重试')),
          );
        }
      } finally {
        if (mounted) {
          _saving = false;
          _refresh();
        }
      }
      return;
    }
    await bridge.invokeMethod('editDevice', {
      'id': d['device_id'],
      'alias': alias,
      'keep': keep,
    });
    widget.onEdited?.call();
    if (mounted) _refresh();
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(
      title: const Text('设备管理'),
      actions: [
        IconButton(
          tooltip: '刷新列表',
          onPressed: _saving ? null : _refresh,
          icon: const Icon(Icons.refresh_rounded),
        ),
      ],
    ),
    body: FutureBuilder<List<dynamic>?>(
      future: devices,
      builder: (context, s) {
        if (s.connectionState == ConnectionState.waiting) {
          return const Center(child: CircularProgressIndicator());
        }
        if (s.hasError) return const Center(child: Text('设备列表读取失败，请刷新'));
        final list = s.data ?? [];
        if (list.isEmpty) return const Center(child: Text('暂无设备'));
        return ListView.builder(
          itemCount: list.length,
          itemBuilder: (_, i) {
            final d = list[i] as Map;
            final id = d['device_id'] as String;
            final online = d['online'] == true || d['lan_reachable'] == true;
            return ListTile(
              key: ValueKey(id),
              title: Text(
                (d['alias'] as String? ?? '').isEmpty ? d['name'] : d['alias'],
              ),
              subtitle: Text(
                '${d['platform']} · ${online ? '在线' : '离线'}${d['keep'] == true ? ' · 离线可选' : ''}${d['default_pull_source'] == true ? ' · 默认拉取来源' : ''}\nID：$id',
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
                  if (!online)
                    IconButton(
                      tooltip: '移除离线设备',
                      icon: const Icon(Icons.delete_outline),
                      onPressed: _saving ? null : () => _remove(d),
                    ),
                ],
              ),
              onTap: _saving ? null : () => edit(d),
            );
          },
        );
      },
    ),
  );
}
