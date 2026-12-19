import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../services/native_bridge.dart';
import 'fl_card.dart';

class BackgroundOnlineCard extends StatefulWidget {
  const BackgroundOnlineCard({super.key});

  @override
  State<BackgroundOnlineCard> createState() => _BackgroundOnlineCardState();
}

class _BackgroundOnlineCardState extends State<BackgroundOnlineCard> {
  late final AppLifecycleListener _lifecycle;
  BackgroundOnlineState? _state;
  String? _error;
  bool _busy = false;
  bool _stale = false;
  bool _refreshPending = false;

  @override
  void initState() {
    super.initState();
    _lifecycle = AppLifecycleListener(onResume: _refresh);
    _refresh();
  }

  @override
  void dispose() {
    _lifecycle.dispose();
    super.dispose();
  }

  void _refresh() {
    // A permission dialog may resume the app while a write is in flight.
    if (_busy) {
      _refreshPending = true;
      return;
    }
    _sync();
  }

  Future<void> _sync([bool? enabled]) async {
    if (_busy) return;
    setState(() => _busy = true);
    BackgroundOnlineState? result;
    String? error;
    try {
      result = await (enabled == null
          ? NativeBridge.getBackgroundOnline()
          : NativeBridge.setBackgroundOnline(enabled));
      if (result.message.isNotEmpty) {
        error = result.message;
      } else if (enabled != null && result.enabled != enabled) {
        error = '设置未生效，请重试';
      }
    } on MissingPluginException {
      error = '当前版本不支持后台保持在线';
    } on PlatformException catch (e) {
      error = e.message?.trim();
    } on FormatException {
      error = '无法读取后台服务状态，请检查应用版本';
    }
    if (!mounted) return;
    setState(() {
      _busy = false;
      _stale = result == null;
      _state = result ?? _state;
      _error = result == null && (error == null || error.isEmpty)
          ? '操作失败，请刷新重试'
          : error;
    });
    if (_refreshPending) {
      _refreshPending = false;
      // Don't immediately erase a failed write's permission guidance.
      if (enabled == null || _error == null) _refresh();
    }
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final state = _state;
    final status = _busy
        ? '正在更新…'
        : state == null || _stale
        ? '状态未知'
        : '${state.enabled ? '已开启' : '已关闭'} · 常驻服务${state.active ? '运行中' : '未运行'}';
    return FlCard(
      padding: const EdgeInsets.all(16),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    const Text(
                      '后台保持在线',
                      style: TextStyle(
                        fontSize: 14.5,
                        fontWeight: FontWeight.w600,
                      ),
                    ),
                    const SizedBox(height: 2),
                    Text(
                      status,
                      style: TextStyle(
                        fontSize: 12,
                        color: scheme.onSurfaceVariant,
                      ),
                    ),
                  ],
                ),
              ),
              IconButton(
                tooltip: '刷新后台服务状态',
                onPressed: _busy ? null : _refresh,
                icon: const Icon(Icons.refresh_rounded, size: 20),
              ),
              Semantics(
                label: '后台保持在线',
                child: Switch(
                  value: state?.enabled ?? false,
                  onChanged: _busy || state == null || _stale ? null : _sync,
                ),
              ),
            ],
          ),
          const SizedBox(height: 6),
          Text(
            '开启后，锁屏或回到桌面时服务会继续运行，显示常驻通知并额外耗电。服务运行不代表对端在线。\n从最近任务划掉会暂时下线并暂停传输，需手动继续。',
            style: TextStyle(
              fontSize: 12,
              height: 1.5,
              color: scheme.onSurfaceVariant,
            ),
          ),
          if (!_busy && _error != null) ...[
            const SizedBox(height: 6),
            Text(_error!, style: TextStyle(fontSize: 12, color: scheme.error)),
          ],
        ],
      ),
    );
  }
}
