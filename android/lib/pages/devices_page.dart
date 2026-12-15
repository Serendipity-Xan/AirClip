import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

class DevicesPage extends StatefulWidget {
  const DevicesPage({super.key});
  @override
  State<DevicesPage> createState() => _DevicesState();
}

class _DevicesState extends State<DevicesPage> {
  static const bridge = MethodChannel('com.airclip/native');
  late Future<List<dynamic>?> devices = bridge.invokeListMethod(
    'managedDevices',
  );
  Future<void> edit(Map d) async {
    var alias = d['alias'] as String? ?? '';
    var keep = d['keep'] == true;
    final save = await showDialog<bool>(
      context: context,
      builder: (ctx) => StatefulBuilder(
        builder: (ctx, update) => AlertDialog(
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
                subtitle: const Text('关闭后同时取消该设备的默认目标设置'),
                value: keep,
                onChanged: (v) => update(() => keep = v),
              ),
            ],
          ),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(ctx),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () => Navigator.pop(ctx, true),
              child: const Text('保存'),
            ),
          ],
        ),
      ),
    );
    if (save != true) return;
    await bridge.invokeMethod('editDevice', {
      'id': d['device_id'],
      'alias': alias,
      'keep': keep,
    });
    if (mounted) {
      setState(() => devices = bridge.invokeListMethod('managedDevices'));
    }
  }

  @override
  Widget build(BuildContext context) => Scaffold(
    appBar: AppBar(title: const Text('设备管理')),
    body: FutureBuilder<List<dynamic>?>(
      future: devices,
      builder: (context, s) {
        final list = s.data ?? [];
        if (list.isEmpty) return const Center(child: Text('暂无设备'));
        return ListView.builder(
          itemCount: list.length,
          itemBuilder: (_, i) {
            final d = list[i] as Map;
            final id = d['device_id'] as String;
            return ListTile(
              title: Text(
                (d['alias'] as String? ?? '').isEmpty ? d['name'] : d['alias'],
              ),
              subtitle: Text(
                '${d['platform']} · …${id.substring(id.length > 6 ? id.length - 6 : 0)}${d['keep'] == true ? ' · 离线可选' : ''}',
              ),
              trailing: const Icon(Icons.edit_outlined),
              onTap: () => edit(d),
            );
          },
        );
      },
    ),
  );
}
