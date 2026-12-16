import 'dart:async';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import '../theme/airclip_page_route.dart';
import 'fl_card.dart';

const _bridge = MethodChannel('com.airclip/native');
typedef _Row = Map<Object?, Object?>;
String _bytes(int n) => n >= 1048576
    ? '${(n / 1048576).toStringAsFixed(1)} MB'
    : n >= 1024
    ? '${(n / 1024).toStringAsFixed(1)} KB'
    : '$n B';

bool _live(_Row row) => row['state'] == 'running' || row['state'] == 'paused';
bool _needsConsent(_Row row) => (row['wanRequest'] as int? ?? 0) > 0;
const _wanWarning = 'USB 有线连接已断开。改用公网可能消耗移动流量，也可能通过服务器中转。';

Future<void> _answerWan(_Row row, bool allow) async {
  try {
    await _bridge.invokeMethod('controlTransfers', {
      'ids': [row['id']],
      'state': allow ? 'allowWan' : 'denyWan',
      'wanRequest': row['wanRequest'],
    });
  } on PlatformException {
    // A still-pending request is presented again after the next snapshot.
  } on MissingPluginException {
    // Native timeout defaults to rejection even if the bridge disconnects.
  }
}

/// The app polls tasks even when the transfer page isn't open.
class WanConfirmation {
  DialogRoute<bool>? _dialog;
  int? _request;

  void update(NavigatorState? navigator, List<Map<Object?, Object?>> rows) {
    if (navigator == null) return;
    final pending = rows.where(_needsConsent);
    final dialog = _dialog;
    if (dialog != null) {
      if (!pending.any((row) => row['wanRequest'] == _request) &&
          dialog.isActive) {
        navigator.removeRoute(dialog);
      }
      return;
    }
    final row = pending.firstOrNull;
    if (row == null) return;
    _request = row['wanRequest'] as int;
    final route = DialogRoute<bool>(
      context: navigator.context,
      barrierDismissible: false,
      builder: (context) => AlertDialog(
        title: const Text('改用公网继续传输？'),
        scrollable: true,
        content: Text(
          '${row['peer']} · ${row['name']}\n\n$_wanWarning\n两分钟内未确认将拒绝切换。',
        ),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(context, false),
            child: const Text('拒绝'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(context, true),
            child: const Text('同意使用公网'),
          ),
        ],
      ),
    );
    _dialog = route;
    navigator.push(route).then((allow) async {
      await _answerWan(row, allow == true);
      _dialog = null;
      _request = null;
    });
  }
}

class TransferTasks extends StatefulWidget {
  const TransferTasks({super.key, this.batch, this.sending});
  final String? batch;
  final bool? sending;
  @override
  State<TransferTasks> createState() => _TransferTasksState();
}

class _TransferTasksState extends State<TransferTasks>
    with WidgetsBindingObserver {
  List<_Row> rows = [], outgoing = [];
  final selected = <String>{};
  String? opened;
  Timer? timer;
  bool busy = false, fetching = false;
  DateTime next = DateTime(0);
  bool get detail => widget.batch != null;
  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    start();
  }

  void start() {
    timer?.cancel();
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (mounted) refresh();
    });
    timer = Timer.periodic(const Duration(milliseconds: 350), (_) => refresh());
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      start();
    } else {
      timer?.cancel();
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    timer?.cancel();
    super.dispose();
  }

  Future<void> refresh() async {
    if (busy || !mounted || !(ModalRoute.of(context)?.isCurrent ?? true)) {
      return;
    }
    busy = true;
    try {
      final data = await _bridge.invokeListMethod<_Row>('transferTasks') ?? [];
      if (!mounted) return;
      if (data.isNotEmpty || rows.isNotEmpty) {
        setState(() => rows = data);
      }
      if (!detail && widget.sending != false && DateTime.now().isAfter(next)) {
        unawaited(loadOutgoing());
      }
    } on MissingPluginException {
      timer?.cancel();
    } on PlatformException {
      /* Retry after a native lifecycle change. */
    } finally {
      busy = false;
    }
  }

  Future<void> loadOutgoing([String? id]) async {
    if (fetching) return;
    fetching = true;
    try {
      if (id != null) {
        await _bridge.invokeMethod('outgoing', {'transfer_id': id});
      }
      final list = await _bridge.invokeListMethod<_Row>('outgoing') ?? [];
      if (mounted) setState(() => outgoing = list);
    } on PlatformException {
      if (id != null && mounted) {
        ScaffoldMessenger.of(
          context,
        ).showSnackBar(const SnackBar(content: Text('撤回失败，请刷新后重试')));
      }
    } finally {
      next = DateTime.now().add(const Duration(seconds: 8));
      fetching = false;
    }
  }

  Future<void> control(
    List<_Row> items,
    String state, {
    bool confirm = false,
  }) async {
    final ids = items
        .where(
          (e) => switch (state) {
            'retry' => e['state'] == 'failed' && e['canRetry'] == true,
            'dismiss' => e['state'] == 'failed',
            'cancelled' => _live(e) || e['state'] == 'failed',
            _ => _live(e),
          },
        )
        .map((e) => e['id'] as String)
        .toList();
    if (ids.isEmpty) return;
    if (confirm && state == 'cancelled') {
      final yes = await showDialog<bool>(
        context: context,
        builder: (ctx) => AlertDialog(
          title: Text('停止剩余 ${ids.length} 项？'),
          content: const Text('未完成的临时文件和对应暂存将清理。原文件和已完成的文件会保留。'),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(ctx),
              child: const Text('返回'),
            ),
            FilledButton(
              onPressed: () => Navigator.pop(ctx, true),
              child: const Text('确认删除'),
            ),
          ],
        ),
      );
      if (yes != true) return;
    }
    await _bridge.invokeMethod('controlTransfers', {
      'ids': ids,
      'whole': !detail,
      'state': state,
    });
    if (!mounted) return;
    setState(() {
      selected.clear();
      opened = null;
    });
    await refresh();
  }

  void toggle(String id) {
    setState(() {
      opened = null;
      if (!selected.remove(id)) selected.add(id);
    });
  }

  @override
  Widget build(BuildContext context) {
    final groups = <String, List<_Row>>{};
    final done = <_Row>[];
    for (final row in rows) {
      if (detail && row['batch'] != widget.batch) continue;
      if (widget.sending != null && row['sending'] != widget.sending) continue;
      if (detail && row['state'] == 'done') {
        done.add(row);
        continue;
      }
      final key = row[detail ? 'id' : 'batch'] as String;
      (groups[key] ??= []).add(row);
    }
    groups.removeWhere((_, files) => files.every((v) => v['state'] == 'done'));
    selected.retainAll(groups.keys.toSet());
    final chosen = groups.entries
        .where((e) => selected.contains(e.key))
        .expand((e) => e.value)
        .toList();
    final scheme = Theme.of(context).colorScheme;
    final showPending =
        !detail && widget.sending != false && outgoing.isNotEmpty;
    if (!detail && groups.isEmpty && !showPending) {
      return const Padding(
        padding: EdgeInsets.only(top: 72),
        child: Center(child: Text('暂无正在传输的任务')),
      );
    }
    final controls = Row(
      children: [
        if (selected.isEmpty) ...[
          Expanded(
            child: Text(
              detail ? '${groups.length} 个文件' : '${groups.length} 个批次',
              style: Theme.of(context).textTheme.titleSmall,
            ),
          ),
          TextButton(
            onPressed: () => setState(() => selected.addAll(groups.keys)),
            child: const Text('全选'),
          ),
        ] else ...[
          IconButton(
            onPressed: () => setState(selected.clear),
            icon: const Icon(Icons.close),
            tooltip: '退出多选',
          ),
          Expanded(
            child: FittedBox(
              fit: BoxFit.scaleDown,
              alignment: Alignment.centerLeft,
              child: Text('已选 ${selected.length}'),
            ),
          ),
          TextButton(
            onPressed: () => setState(() => selected.addAll(groups.keys)),
            child: const Text('全选'),
          ),
          IconButton(
            tooltip: '暂停',
            onPressed: chosen.any(_live)
                ? () => control(chosen, 'paused')
                : null,
            icon: const Icon(Icons.pause),
          ),
          IconButton(
            tooltip: '继续',
            onPressed: chosen.any(_live)
                ? () => control(chosen, 'running')
                : null,
            icon: const Icon(Icons.play_arrow),
          ),
          IconButton(
            tooltip: '删除',
            onPressed: () => control(chosen, 'cancelled', confirm: true),
            icon: Icon(Icons.delete_outline, color: scheme.error),
          ),
        ],
      ],
    );
    final entries = groups.entries.toList();
    Widget card(int i) {
      final e = entries[i];
      final files = e.value;
      final first = files.first;
      final unfinished = files.where((v) => v['state'] != 'done').toList();
      final active = unfinished.where(_live).toList();
      final failed = unfinished.where((v) => v['state'] == 'failed').toList();
      final retryable = failed.any((v) => v['canRetry'] == true);
      final pending = active.where(_needsConsent).firstOrNull;
      final primary = pending ?? active.firstOrNull ?? unfinished.first;
      final error = failed.firstOrNull?['error'] as String? ?? '';
      final fallback = primary['fallback'] as String? ?? '';
      final note = primary['note'] as String? ?? '';
      final batch =
          !detail && ((first['total'] as int) > 1 || files.length > 1);
      final paused =
          active.isNotEmpty && active.every((v) => v['state'] == 'paused');
      final remote =
          active.isNotEmpty && active.every((v) => v['remote'] == true);
      int sum(String k) => files.fold(
        0,
        (s, v) => s + ((v[k] as int?) ?? 0).clamp(0, 1 << 60).toInt(),
      );
      final size = sum('size'), bytes = sum('bytes'), speed = sum('speed');
      final percent = size > 0 ? (bytes / size).clamp(0.0, 1.0) : null;
      final direction = first['sending'] == true ? '发往' : '来自';
      final status = pending != null
          ? '等待公网确认'
          : active.isEmpty && failed.isNotEmpty
          ? '传输失败'
          : active.isEmpty
          ? '正在重试'
          : remote
          ? '对方已暂停'
          : paused
          ? '已暂停'
          : active.any((v) => v['state'] == 'paused' || v['remote'] == true)
          ? '部分暂停'
          : speed > 0
          ? '${_bytes(speed)}/s'
          : '准备中';
      final label = batch
          ? '${first['total']} 个文件 · 已完成 ${files.length - unfinished.length} 项'
          : first['name'] as String;
      void tap() {
        if (opened != null) {
          setState(() => opened = null);
        } else if (selected.isNotEmpty) {
          toggle(e.key);
        } else if (batch) {
          Navigator.push(
            context,
            AirClipPageRoute<void>(
              builder: (ctx) => Scaffold(
                appBar: AppBar(title: const Text('传输详情')),
                body: TransferTasks(batch: e.key),
              ),
            ),
          );
        } else {
          if (active.isNotEmpty) setState(() => opened = e.key);
        }
      }

      Widget action(String text, Color color, VoidCallback? callback) =>
          Expanded(
            child: Material(
              color: color,
              child: InkWell(
                onTap: callback,
                child: Center(
                  child: Text(
                    text,
                    style: const TextStyle(
                      color: Colors.white,
                      fontWeight: FontWeight.bold,
                    ),
                  ),
                ),
              ),
            ),
          );
      return Padding(
        key: ValueKey(e.key),
        padding: const EdgeInsets.only(bottom: 10),
        child: GestureDetector(
          onLongPress: () => toggle(e.key),
          onHorizontalDragEnd: (d) {
            if (selected.isEmpty && active.isNotEmpty) {
              setState(
                () => opened = (d.primaryVelocity ?? 0) <= 0 ? e.key : null,
              );
            }
          },
          child: ClipRRect(
            borderRadius: BorderRadius.circular(20),
            child: Stack(
              children: [
                if (active.isNotEmpty)
                  Positioned.fill(
                    child: Align(
                      alignment: Alignment.centerRight,
                      child: SizedBox(
                        width: 164,
                        child: Row(
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            action(
                              '${batch ? '全部' : ''}${paused ? '继续' : '暂停'}',
                              paused ? Colors.teal : Colors.orange.shade800,
                              () =>
                                  control(files, paused ? 'running' : 'paused'),
                            ),
                            action(
                              batch ? '全部删除' : '删除',
                              Colors.red.shade700,
                              () => control(files, 'cancelled', confirm: batch),
                            ),
                          ],
                        ),
                      ),
                    ),
                  ),
                AnimatedContainer(
                  duration: const Duration(milliseconds: 170),
                  curve: Curves.easeOut,
                  transform: Matrix4.translationValues(
                    opened == e.key && active.isNotEmpty ? -164 : 0,
                    0,
                    0,
                  ),
                  child: FlCard(
                    padding: const EdgeInsets.all(15),
                    borderRadius: 20,
                    onTap: tap,
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Row(
                          children: [
                            if (selected.isNotEmpty)
                              Checkbox(
                                value: selected.contains(e.key),
                                onChanged: (_) => toggle(e.key),
                              )
                            else
                              TransferFileIcon(
                                sending: first['sending'] == true,
                                icon: Icons.insert_drive_file_rounded,
                                color: scheme.primary,
                              ),
                            const SizedBox(width: 12),
                            Expanded(
                              child: Text(
                                label,
                                maxLines: 1,
                                overflow: TextOverflow.ellipsis,
                                style: const TextStyle(
                                  fontSize: 14.5,
                                  fontWeight: FontWeight.w700,
                                ),
                              ),
                            ),
                            if (percent != null)
                              Text(
                                '${(percent * 100).floor()}%',
                                style: TextStyle(
                                  color: scheme.primary,
                                  fontWeight: FontWeight.w700,
                                ),
                              ),
                            if (batch) const Icon(Icons.chevron_right),
                          ],
                        ),
                        const SizedBox(height: 8),
                        Text(
                          '$direction ${first['peer']} · ${switch (primary['route']) {
                            'usb' => 'USB 有线',
                            'lan' => '局域网直连',
                            'p2p' => 'P2P 直连',
                            'stream' || 'relay' => '公网中转',
                            'offline' => '离线暂存',
                            _ => '连接中',
                          }}',
                          style: Theme.of(context).textTheme.bodySmall,
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                        ),
                        const SizedBox(height: 10),
                        LinearProgressIndicator(
                          value:
                              percent ??
                              (active.isEmpty ||
                                      pending != null ||
                                      paused ||
                                      remote
                                  ? 0
                                  : null),
                          borderRadius: BorderRadius.circular(8),
                          minHeight: 4,
                          color: active.isEmpty && failed.isNotEmpty
                              ? scheme.error
                              : paused || remote || pending != null
                              ? Colors.orange
                              : scheme.primary,
                        ),
                        const SizedBox(height: 6),
                        Text(
                          '${_bytes(bytes)} / ${size > 0 ? _bytes(size) : '未知大小'} · $status',
                          style: Theme.of(context).textTheme.bodySmall,
                        ),
                        if (note.isNotEmpty && _live(primary)) Text(note),
                        if (fallback.isNotEmpty) Text('回退原因 · $fallback'),
                        if (pending != null) ...[
                          const SizedBox(height: 8),
                          Text(
                            batch
                                ? '${pending['name']}\n$_wanWarning'
                                : _wanWarning,
                          ),
                          Wrap(
                            spacing: 8,
                            children: [
                              TextButton(
                                onPressed: () => _answerWan(pending, false),
                                child: const Text('拒绝'),
                              ),
                              FilledButton(
                                onPressed: () => _answerWan(pending, true),
                                child: const Text('同意使用公网'),
                              ),
                            ],
                          ),
                        ],
                        if (failed.isNotEmpty) ...[
                          const SizedBox(height: 8),
                          Text(
                            batch
                                ? '${failed.length} 项失败 · 点击查看详情'
                                : error.isEmpty
                                ? '传输中断'
                                : error,
                            style: TextStyle(color: scheme.error),
                          ),
                          Wrap(
                            spacing: 8,
                            children: [
                              if (retryable)
                                OutlinedButton(
                                  onPressed: () => control(failed, 'retry'),
                                  child: Text(batch ? '重试失败项' : '重试'),
                                ),
                              TextButton(
                                onPressed: () => control(failed, 'dismiss'),
                                child: Text(batch ? '忽略失败项' : '忽略'),
                              ),
                            ],
                          ),
                        ],
                      ],
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      );
    }

    if (detail) {
      return Column(
        children: [
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: controls,
          ),
          Expanded(
            child: ListView.builder(
              padding: const EdgeInsets.all(16),
              itemCount: groups.length + 1,
              itemBuilder: (ctx, i) => i < groups.length
                  ? card(i)
                  : done.isNotEmpty
                  ? ExpansionTile(
                      title: Text('已完成 · ${done.length}'),
                      children: [
                        for (final f in done)
                          ListTile(
                            title: Text('${f['name']}'),
                            subtitle: (f['fallback'] as String? ?? '').isEmpty
                                ? null
                                : Text('回退原因 · ${f['fallback']}'),
                          ),
                      ],
                    )
                  : groups.isEmpty
                  ? const Center(child: Text('没有进行中的文件'))
                  : const SizedBox.shrink(),
            ),
          ),
        ],
      );
    }
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        if (groups.isNotEmpty) ...[
          controls,
          for (var i = 0; i < groups.length; i++) card(i),
        ],
        if (showPending)
          ExpansionTile(
            tilePadding: EdgeInsets.zero,
            title: Text('待对方接收 · ${outgoing.length}'),
            children: [
              for (final item in outgoing)
                ListTile(
                  contentPadding: EdgeInsets.zero,
                  title: Text(
                    '${item['name']}',
                    overflow: TextOverflow.ellipsis,
                  ),
                  subtitle: Text(
                    '${DateTime.fromMillisecondsSinceEpoch((item['expires'] as int) * 1000).toString().substring(0, 16)} 到期',
                  ),
                  trailing: TextButton(
                    onPressed: fetching
                        ? null
                        : () => loadOutgoing(item['id'] as String),
                    child: const Text('撤回'),
                  ),
                ),
            ],
          ),
      ],
    );
  }
}
