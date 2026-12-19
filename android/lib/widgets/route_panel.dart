import 'dart:async';
import 'dart:io';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import '../models/airclip_models.dart';

class RoutePanel extends StatelessWidget {
  const RoutePanel({
    super.key,
    required this.config,
    this.peer,
    this.expanded = false,
  });
  final AirClipConfig config;
  final DeviceInfo? peer;
  final bool expanded;
  static const bridge = MethodChannel('com.airclip/native');
  static final state = ValueNotifier<Map>(const {});
  static int _revision = 0;
  static bool _busy = false;
  static void removeLocalRow(String id) {
    // A reply started before removal must not put the old address back.
    _revision++;
    _busy = false;
    final rows = Map.of(state.value['rows'] as Map? ?? const {})..remove(id);
    state.value = {...state.value, 'rows': rows};
  }

  static Future<bool> sync([Map? change]) async {
    if (_busy && change == null) return false;
    final request = ++_revision;
    _busy = true;
    try {
      final result = await bridge.invokeMapMethod('routes', change);
      if (request != _revision) return false;
      if (result != null) state.value = result;
      if (change != null) {
        _busy = false;
        unawaited(sync());
      }
      return result?['ok'] == true;
    } on PlatformException {
      if (request == _revision) {
        state.value = {...state.value, 'ok': false, 'serverError': '通道设置读写失败'};
      }
      return false;
    } on MissingPluginException {
      return false;
    } finally {
      if (request == _revision) _busy = false;
    }
  }

  static Map row(String? id) => state.value['rows']?[id] as Map? ?? const {};
  static int mask(AirClipConfig cfg, String? id) =>
      row(id)['mask'] as int? ??
      ((cfg.allowLan ? 1 : 0) | (cfg.effectiveVpsEnabled ? 6 : 0));
  static String names(int mask) => [
    if (mask & 1 != 0) '局域网直连',
    if (mask & 2 != 0) 'P2P 直连',
    if (mask & 4 != 0) '公网中转',
  ].join(' → ');
  static String description(AirClipConfig config, String? id, {bool showError = true}) {
    final source = row(id)['source'];
    final label = names(mask(config, id));
    if (row(id)['conflict'] != null) return '$label · 两端都改过，请选择';
    final detail = source == null ? label : '$label · 来自$source';
    final error = state.value['serverError'];
    if (showError && error != null && state.value['disconnect'] != true) {
      return '$detail · $error';
    }
    return row(id)['pending'] == true ? '$detail · 待同步确认' : detail;
  }

  static Future<void> edit(
    BuildContext context,
    String id,
    String name,
    AirClipConfig cfg,
  ) async {
    final current = mask(cfg, id);
    final conflict = row(id)['conflict'] as int?;
    var bits = current;
    String address = row(id)['address'] ?? '';
    String? error;
    final save = await showModalBottomSheet<bool>(
      context: context,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      builder: (ctx) => StatefulBuilder(
        builder: (ctx, update) => SingleChildScrollView(
          padding: EdgeInsets.fromLTRB(
            22,
            0,
            22,
            MediaQuery.viewInsetsOf(ctx).bottom + 26,
          ),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            mainAxisSize: MainAxisSize.min,
            children: [
              Text(name, style: Theme.of(ctx).textTheme.titleLarge),
              const SizedBox(height: 5),
              const Text('保存后本机立即生效，已开始的批次继续使用原通道。'),
              if (cfg.hasServerUrl)
                Text(state.value['disconnect'] == true
                    ? '已完全断开服务器，当前仅通过局域网同步设置。'
                    : '即使只选局域网直连，也会通过服务器同步通道设置。'),
              if (conflict != null) ...[
                const SizedBox(height: 12),
                const Text('两端都修改过设置，无法确定先后。请选择要保留的设置，或在下方重新调整。'),
                for (final option in [(current, '本机'), (conflict, name)])
                  ListTile(
                    contentPadding: EdgeInsets.zero,
                    leading: Icon(
                      bits == option.$1
                          ? Icons.radio_button_checked
                          : Icons.radio_button_off,
                    ),
                    title: Text(option.$2),
                    subtitle: Text(names(option.$1)),
                    onTap: () => update(() => bits = option.$1),
                  ),
              ],
              for (final (bit, title, hint) in const [
                (1, '局域网直连', '同一局域网内的设备可直接传输文件'),
                (2, 'P2P 直连', '服务器协助连接，文件在两端直传'),
                (4, '公网中转', '主动发送需逐批确认，可在线转发或离线暂存'),
              ])
                SwitchListTile(
                  contentPadding: EdgeInsets.zero,
                  title: Text(title),
                  subtitle: Text(hint),
                  value: bits & bit != 0,
                  onChanged: bit != 1 && !cfg.hasServerUrl
                      ? null
                      : (enabled) => update(() {
                          bits = enabled ? bits | bit : bits & ~bit;
                          error = null;
                        }),
                ),
              if (!cfg.hasServerUrl) const Text('使用 P2P 或中转前，请先配置服务器。'),
              const SizedBox(height: 12),
              TextFormField(
                initialValue: address,
                onChanged: (v) => address = v.trim(),
                decoration: const InputDecoration(
                  labelText: '对方的虚拟局域网 IP 和端口（可选）',
                  hintText: '10.0.0.2:18443',
                ),
              ),
              if (error != null)
                Text(
                  error!,
                  style: TextStyle(color: Theme.of(ctx).colorScheme.error),
                ),
              const SizedBox(height: 16),
              FilledButton(
                onPressed: () {
                  if (bits == 0) {
                    update(() => error = '请至少开启一种通道');
                    return;
                  }
                  if (address.isNotEmpty) {
                    final uri = Uri.tryParse('https://$address');
                    if (uri == null ||
                        !uri.hasPort ||
                        uri.port <= 0 ||
                        uri.port > 65535 ||
                        uri.userInfo.isNotEmpty ||
                        uri.path.isNotEmpty ||
                        uri.hasQuery ||
                        uri.hasFragment ||
                        InternetAddress.tryParse(uri.host) == null) {
                      update(() => error = '请填写 IP 和有效端口');
                      return;
                    }
                  }
                  Navigator.pop(ctx, true);
                },
                child: const Text('保存'),
              ),
            ],
          ),
        ),
      ),
    );
    if (save == true) {
      final saved = await sync({'id': id, 'mask': bits, 'address': address});
      if (context.mounted) {
        ScaffoldMessenger.of(context).showSnackBar(
          SnackBar(content: Text(saved ? '本机已生效，连接后自动同步' : '保存失败，请重试')),
        );
      }
    }
  }

  @override
  Widget build(BuildContext context) => ValueListenableBuilder(
    valueListenable: state,
    builder: (context, data, _) {
      final id = peer?.deviceId;
      final disconnected = data['disconnect'] == true;
      if (!expanded) {
        return ListTile(
          contentPadding: EdgeInsets.zero,
          minVerticalPadding: 0,
          leading: const Icon(Icons.alt_route_rounded),
          title: Text(
            disconnected ? '已断开服务器' : '传输通道',
            style: Theme.of(context).textTheme.titleSmall,
          ),
          subtitle: Text(
            id == null ? '连接设备后配置' : description(config, id),
            style: Theme.of(context).textTheme.bodySmall,
          ),
          trailing: const Icon(Icons.chevron_right),
          onTap: id == null
              ? null
              : () => edit(context, id, peer!.name, config),
        );
      }
      final rows = data['rows'] as Map? ?? {};
      return Column(
        children: [
          if (rows.isEmpty) const Text('配对设备后，可分别设置局域网直连、P2P 直连和公网中转。'),
          for (final id in rows.keys)
            ListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(rows[id]['name'] ?? '已配对设备'),
              subtitle: Text(description(config, id, showError: false)),
              trailing: const Icon(Icons.chevron_right),
              onTap: () =>
                  edit(context, id, rows[id]['name'] ?? '已配对设备', config),
            ),
          if (config.hasServerUrl)
            SwitchListTile(
              contentPadding: EdgeInsets.zero,
              title: const Text('完全断开服务器'),
              subtitle: const Text('关闭服务器连接、P2P 和中转，局域网仍可交换通道设置。'),
              value: disconnected,
              onChanged: (v) => sync({'disconnect': v}),
            ),
          if (config.hasServerUrl && !disconnected && data['serverError'] != null)
            Text('${data['serverError']}，将自动重试。'),
        ],
      );
    },
  );
}
