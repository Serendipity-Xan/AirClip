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
    this.onConfigureServer,
  });
  final AirClipConfig config;
  final DeviceInfo? peer;
  final bool expanded;
  final VoidCallback? onConfigureServer;
  static const bridge = MethodChannel('com.airclip/native');
  static final state = ValueNotifier<Map>(const {});
  static int _revision = 0;
  static bool _busy = false;
  static bool _writing = false;
  static void resetForGroup({bool loading = false}) {
    _revision++;
    _busy = _writing = false;
    state.value = loading ? const {'loading': true} : const {};
  }

  static void removeLocalRow(String id) {
    // A reply started before removal must not put the old address back.
    _revision++;
    _busy = _writing = false;
    final rows = Map.of(state.value['rows'] as Map? ?? const {})..remove(id);
    state.value = {...state.value, 'rows': rows};
  }

  static Future<bool> sync([Map? change]) async {
    if (_writing || (_busy && change == null)) return false;
    final request = ++_revision;
    _busy = true;
    _writing = change != null;
    try {
      final result = await bridge.invokeMapMethod('routes', change);
      if (request != _revision) return false;
      if (result != null) {
        state.value = {
          ...result,
          if (change?['id'] != null && result['epoch'] == state.value['epoch'])
            'serverError': state.value['serverError'],
        };
      }
      if (change != null) {
        _busy = _writing = false;
        unawaited(sync());
      }
      return result?['ok'] == true;
    } on PlatformException {
      if (request == _revision) {
        state.value = {
          ...state.value,
          'ok': false,
          'readError': '通道设置已变化或读写失败，请刷新后重试',
        };
        if (change != null) {
          _busy = _writing = false;
          unawaited(sync());
        }
      }
      return false;
    } on MissingPluginException {
      return false;
    } finally {
      if (request == _revision) _busy = _writing = false;
    }
  }

  static Map row(String? id) => state.value['rows']?[id] as Map? ?? const {};
  static bool pending(String? id) =>
      state.value['loading'] == true ||
      (state.value['rows'] != null && id != null && row(id).isEmpty);

  static String? restriction(AirClipConfig cfg) {
    if (cfg.invalidServerUrl) return '服务器地址无效';
    if (!cfg.hasServerUrl || state.value['hasServer'] == false) return '未配置服务器';
    if (state.value['disconnect'] == true) return '已完全断开服务器';
    return null;
  }

  static int preference(AirClipConfig cfg, String? id) {
    final saved =
        row(id)['mask'] as int? ??
        ((cfg.allowLan ? 1 : 0) | (cfg.allowVps ? 6 : 0));
    return saved >= 1 && saved <= 7 ? saved : 0;
  }

  static int mask(AirClipConfig cfg, String? id) => pending(id)
      ? 0
      : preference(cfg, id) & (restriction(cfg) == null ? 7 : 1);
  static String names(int mask) => [
    if (mask & 1 != 0) '局域网直连',
    if (mask & 2 != 0) 'P2P 直连',
    if (mask & 4 != 0) '公网中转',
  ].join(' → ');
  static String description(
    AirClipConfig config,
    String? id, {
    bool showError = true,
  }) {
    if (pending(id)) return state.value['readError'] as String? ?? '正在读取通道设置';
    final source = row(id)['source'];
    final effective = mask(config, id);
    final blocked = restriction(config);
    final error = state.value['serverError'];
    return [
      effective == 0 ? '无可用通道' : names(effective),
      if (blocked != null) blocked,
      if (blocked == null && error != null && effective & 6 != 0)
        '公网暂不可用，偏好已保留',
      if (row(id)['conflict'] != null)
        '两端都改过，请选择'
      else if (row(id)['pending'] == true)
        '待同步确认',
      if (source != null) '来自$source',
      if (showError && error != null && blocked == null) error,
    ].join(' · ');
  }

  static Future<void> edit(
    BuildContext context,
    String id,
    String name,
    AirClipConfig cfg, {
    VoidCallback? onConfigureServer,
  }) async {
    final binding = row(id)['binding'];
    if (binding == null) {
      ScaffoldMessenger.of(
        context,
      ).showSnackBar(const SnackBar(content: Text('正在刷新通道设置，请稍后重试')));
      unawaited(sync());
      return;
    }
    final current = preference(cfg, id);
    final conflict = row(id)['conflict'] as int?;
    var bits = mask(cfg, id);
    var changed = false;
    String address = row(id)['address'] ?? '';
    String? error;
    final save = await showModalBottomSheet<bool>(
      context: context,
      showDragHandle: true,
      isScrollControlled: true,
      useSafeArea: true,
      builder: (ctx) => ValueListenableBuilder(
        valueListenable: state,
        builder: (ctx, data, _) {
          final blocked = restriction(cfg);
          final allowed = blocked == null ? 7 : 1;
          if (row(id)['binding'] != binding) {
            return const Padding(
              padding: EdgeInsets.all(24),
              child: Text('设备、服务器或通道设置已变化，请关闭后重新打开。'),
            );
          }
          return StatefulBuilder(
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
                  if (blocked != null) ...[
                    Text('$blocked，P2P 和公网中转不可用。'),
                    if (current & 6 != 0 &&
                        (row(id)['explicit'] != false || current & 1 == 0))
                      Text('已保留偏好「${names(current)}」。只改地址不会修改通道。'),
                    if (onConfigureServer != null)
                      TextButton.icon(
                        onPressed: () => Navigator.pop(ctx, false),
                        icon: const Icon(Icons.settings_outlined),
                        label: Text(!cfg.hasServerUrl ? '配置服务器' : '前往网络与传输'),
                      ),
                  ] else if (data['serverError'] != null)
                    Text('${data['serverError']}，公网暂不可用。可修改偏好，恢复连接后再同步。')
                  else
                    const Text('即使只选局域网直连，也会通过服务器同步通道设置。'),
                  if (conflict != null) ...[
                    const SizedBox(height: 12),
                    const Text('两端都修改过设置，无法确定先后。请选择要保留的设置，或在下方重新调整。'),
                    for (final option in [(current, '本机'), (conflict, name)])
                      ListTile(
                        contentPadding: EdgeInsets.zero,
                        leading: Icon(
                          changed && bits == option.$1
                              ? Icons.radio_button_checked
                              : Icons.radio_button_off,
                        ),
                        title: Text(option.$2),
                        subtitle: Text(names(option.$1)),
                        enabled: option.$1 & allowed == option.$1,
                        onTap: option.$1 & allowed != option.$1
                            ? null
                            : () => update(() {
                                bits = option.$1;
                                changed = true;
                                error = null;
                              }),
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
                      value: bits & allowed & bit != 0,
                      onChanged: bit & allowed == 0
                          ? null
                          : (enabled) => update(() {
                              bits = enabled ? bits | bit : bits & ~bit;
                              changed = true;
                              error = null;
                            }),
                    ),
                  if (blocked != null &&
                      current & 6 != 0 &&
                      bits & 1 != 0 &&
                      !changed)
                    TextButton(
                      onPressed: () => update(() {
                        bits = 1;
                        changed = true;
                      }),
                      child: const Text('将双方偏好改为仅局域网'),
                    ),
                  if (changed)
                    Text('保存后双方偏好将改为「${bits == 0 ? '未选择' : names(bits)}」'),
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
                      if (changed && (bits == 0 || bits & allowed != bits)) {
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
                      if (!changed && address == row(id)['address']) {
                        if (conflict != null) {
                          update(() => error = '请选择要保留的通道，或只修改地址');
                        } else {
                          Navigator.pop(ctx);
                        }
                        return;
                      }
                      Navigator.pop(ctx, true);
                    },
                    child: const Text('保存'),
                  ),
                ],
              ),
            ),
          );
        },
      ),
    );
    if (save == false && context.mounted) onConfigureServer?.call();
    if (save == true) {
      final saved =
          row(id)['binding'] == binding &&
          await sync({
            'id': id,
            'binding': binding,
            if (changed) 'mask': bits,
            'address': address,
          });
      if (context.mounted) {
        ScaffoldMessenger.of(context).showSnackBar(
          SnackBar(
            content: Text(
              !saved
                  ? '保存失败，请刷新后重试'
                  : changed
                  ? '本机已生效，连接后自动同步'
                  : '已保存本机地址，通道偏好未变',
            ),
          ),
        );
      }
    }
  }

  @override
  Widget build(BuildContext context) => ValueListenableBuilder(
    valueListenable: state,
    builder: (context, data, _) {
      final id = peer?.deviceId;
      final disconnected = config.hasServerUrl && data['disconnect'] == true;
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
              : () => edit(
                  context,
                  id,
                  peer!.name,
                  config,
                  onConfigureServer: onConfigureServer,
                ),
        );
      }
      final rows = data['rows'] as Map? ?? {};
      return Column(
        children: [
          if (data['readError'] != null)
            Text(data['readError'])
          else if (data['loading'] == true)
            const Text('正在读取通道设置')
          else if (rows.isEmpty)
            const Text('配对设备后，可分别设置局域网直连、P2P 直连和公网中转。'),
          for (final id in rows.keys)
            ListTile(
              contentPadding: EdgeInsets.zero,
              title: Text(rows[id]['name'] ?? '已配对设备'),
              subtitle: Text(description(config, id, showError: false)),
              trailing: const Icon(Icons.chevron_right),
              onTap: () => edit(
                context,
                id,
                rows[id]['name'] ?? '已配对设备',
                config,
                onConfigureServer: onConfigureServer,
              ),
            ),
          if (config.hasServerUrl)
            SwitchListTile(
              contentPadding: EdgeInsets.zero,
              title: const Text('完全断开服务器'),
              subtitle: const Text('关闭服务器连接、P2P 和中转，局域网仍可交换通道设置。'),
              value: disconnected,
              onChanged: data['epoch'] == null
                  ? null
                  : (v) async {
                      final saved = await sync({
                        'disconnect': v,
                        'epoch': data['epoch'],
                      });
                      if (!saved && context.mounted) {
                        ScaffoldMessenger.of(context).showSnackBar(
                          const SnackBar(
                            content: Text('服务器连接设置已变化或保存失败，请刷新后重试'),
                          ),
                        );
                      }
                    },
            ),
          if (config.hasServerUrl &&
              !disconnected &&
              data['serverError'] != null)
            Text('${data['serverError']}，将自动重试。'),
        ],
      );
    },
  );
}
