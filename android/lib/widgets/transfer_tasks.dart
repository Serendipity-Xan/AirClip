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
bool _gap(_Row row) => row['gap'] == true;
bool _sendGap(_Row row) => row['sendGap'] == true && _live(row);
bool _inGap(_Row row) => _gap(row) || _sendGap(row);
bool _gapPaused(_Row row) =>
    _inGap(row) && (row['state'] == 'paused' || row['remote'] == true);
const _waitForPeer = '等待重新连接后再继续';
bool _peerResume(_Row row) =>
    row['remote'] == true &&
    row['route'] == 'lan' &&
    row['canResumePeer'] == true;
bool _canPause(_Row row) =>
    _live(row) && (!_gap(row) || row['state'] == 'running');
bool _canResume(_Row row) =>
    _live(row) &&
    (!_inGap(row) ||
        (row['gapOnline'] == true &&
            (row['state'] == 'paused' || _peerResume(row))));

// A send gap belongs to the real next file. Only its live handshake may
// release siblings paused by the same batch action, never a queued click.
Iterable<_Row> _resumeTargets(List<_Row> items) {
  final gated = items.where(_sendGap).map((row) => row['batch']).toSet();
  return items.where((row) =>
      _canResume(row) && (_sendGap(row) || !gated.contains(row['batch'])));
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
  bool outgoingLoaded = false;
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
    } on MissingPluginException {
      timer?.cancel();
    } on PlatformException {
      /* Retry after a native lifecycle change. */
    } finally {
      busy = false;
    }
  }

  Future<void> revoke(_Row item) async {
    if (fetching || item['in_flight'] != false) return;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: const Text('撤回这项公网暂存？'),
        content: Text('${item['name']} · ${item['target'] ?? ''}\n撤回后对方将无法领取此项。'),
        actions: [
          TextButton(onPressed: () => Navigator.pop(ctx), child: const Text('取消')),
          FilledButton(
            onPressed: () => Navigator.pop(ctx, true),
            child: const Text('确认撤回'),
          ),
        ],
      ),
    );
    if (mounted && confirmed == true && outgoing.contains(item)) {
      await loadOutgoing(item['id'] as String);
    }
  }

  Future<void> loadOutgoing([String? id]) async {
    if (fetching) return;
    setState(() => fetching = true);
    try {
      if (id != null) {
        await _bridge.invokeMethod('outgoing', {'transfer_id': id});
      }
      final list = await _bridge.invokeListMethod<_Row>('outgoing') ?? [];
      if (mounted) {
        setState(() {
          outgoing = list;
          outgoingLoaded = true;
        });
      }
    } on PlatformException {
      if (mounted) {
        outgoing = [];
        outgoingLoaded = false;
        ScaffoldMessenger.of(context).showSnackBar(SnackBar(
          content: Text(id == null ? '暂存列表不可用' : '撤回结果未确认，请刷新。领取中的项目无法撤回。'),
        ));
      }
    } finally {
      if (mounted) setState(() => fetching = false);
    }
  }

  Future<void> control(
    List<_Row> items,
    String state, {
    bool confirm = false,
  }) async {
    final targets = state == 'running' ? _resumeTargets(items) : items;
    final ids = targets
        .where(
          (e) => switch (state) {
            'retry' => e['state'] == 'failed' && e['canRetry'] == true,
            'dismiss' => e['state'] == 'failed',
            'cancelled' => _live(e) || e['state'] == 'failed',
            'running' => true,
            'paused' => _canPause(e),
            _ => false,
          },
        )
        .map((e) => e['id'] as String)
        .toList();
    if (ids.isEmpty) return;
    final hasGap = items.any(_gap);
    if ((confirm || hasGap) && state == 'cancelled') {
      final yes = await showDialog<bool>(
        context: context,
        builder: (ctx) => AlertDialog(
          title: Text(hasGap ? '停止所选批次的剩余传输？' : '停止剩余 ${ids.length} 项？'),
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
      'whole': !detail || hasGap,
      'state': state,
    });
    if (!mounted) return;
    setState(() {
      selected.clear();
      opened = null;
    });
    await refresh();
  }

  Widget _gapHeader(_Row gap) {
    final resume = _gapPaused(gap);
    final blocked = resume && !_canResume(gap);
    final note = gap['note'] as String? ?? '';
    final status = gap['remote'] == true
        ? '对方已暂停'
        : gap['state'] == 'paused'
        ? '已暂停'
        : '';
    return ListTile(
      title: Text('${gap['name']} · 共 ${gap['total']} 项'),
      subtitle: Text([
        '已完成 ${gap['index']} 项',
        if (status.isNotEmpty) status,
        if (blocked) _waitForPeer,
        if (note.isNotEmpty && note != status && note != gap['name']) note,
      ].join(' · ')),
      trailing: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          IconButton(
            tooltip: blocked ? _waitForPeer : (resume ? '全部继续' : '全部暂停'),
            onPressed: blocked
                ? null
                : () => control([gap], resume ? 'running' : 'paused'),
            icon: Icon(resume ? Icons.play_arrow : Icons.pause),
          ),
          IconButton(
            tooltip: '取消剩余传输',
            onPressed: () => control([gap], 'cancelled'),
            icon: Icon(
              Icons.delete_outline,
              color: Theme.of(context).colorScheme.error,
            ),
          ),
        ],
      ),
    );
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
    _Row? gapControl;
    for (final row in rows) {
      if (detail && row['batch'] != widget.batch) continue;
      if (widget.sending != null && row['sending'] != widget.sending) continue;
      // A gap owns batch controls only. Never list it as a file in details.
      if (_gap(row)) {
        if (!_live(row)) continue;
        if (detail) {
          gapControl = row;
          continue;
        }
      }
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
    final showPending = !detail && widget.sending != false;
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
            onPressed: chosen.any(_canPause)
                ? () => control(chosen, 'paused')
                : null,
            icon: const Icon(Icons.pause),
          ),
          IconButton(
            tooltip: '继续',
            onPressed: _resumeTargets(chosen).isNotEmpty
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
      final gap = files.where(_gap).firstOrNull;
      final first = gap ?? files.first;
      final unfinished = files.where((v) => v['state'] != 'done').toList();
      final active = unfinished.where(_live).toList();
      final failed = unfinished.where((v) => v['state'] == 'failed').toList();
      final retryable = failed.any((v) => v['canRetry'] == true);
      final gate = gap ?? active.where(_sendGap).firstOrNull;
      final primary = gate ?? active.firstOrNull ?? unfinished.first;
      final error = failed.firstOrNull?['error'] as String? ?? '';
      final fallback = primary['fallback'] as String? ?? '';
      final note = primary['note'] as String? ?? '';
      final batch =
          !detail && ((first['total'] as int) > 1 || files.length > 1);
      final paused = gate != null
          ? gate['state'] == 'paused'
          : active.isNotEmpty && active.every((v) => v['state'] == 'paused');
      final remote = gate != null
          ? gate['remote'] == true
          : active.isNotEmpty && active.every((v) => v['remote'] == true);
      final resume = gate != null
          ? _gapPaused(gate)
          : paused || (!batch && _peerResume(primary));
      final blocked = gate != null && resume && !_canResume(gate);
      int sum(String k) => files.fold(
        0,
        (s, v) => s + ((v[k] as int?) ?? 0).clamp(0, 1 << 60).toInt(),
      );
      final size = sum('size'), bytes = sum('bytes'), speed = sum('speed');
      // A receiver only knows sizes for files already announced. Never divide
      // completed bytes by that partial sum as if it were the batch total.
      final total = first['total'] as int? ?? files.length;
      final completed =
          gap?['index'] as int? ?? files.length - unfinished.length;
      final byCount =
          gap != null ||
          (batch && gate != null && bytes >= size) ||
          (batch && first['sending'] == false && files.length < total);
      final percent = !byCount && size > 0
          ? (bytes / size).clamp(0.0, 1.0)
          : null;
      final direction = first['sending'] == true ? '发往' : '来自';
      final status = active.isEmpty && failed.isNotEmpty
          ? '传输失败'
          : active.isEmpty
          ? '正在重试'
          : remote
          ? '对方已暂停'
          : paused
          ? '已暂停'
          : active.any((v) => v['state'] == 'paused' || v['remote'] == true)
          ? '部分暂停'
          : gap != null
          ? gap['name'] as String
          : speed > 0
          ? '${_bytes(speed)}/s'
          : '准备中';
      final label = batch
          ? '$total 个文件 · 已完成 $completed 项'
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
                              '${batch ? '全部' : ''}${resume ? '继续' : '暂停'}',
                              blocked
                                  ? Colors.grey
                                  : resume ? Colors.teal : Colors.orange.shade800,
                              blocked
                                  ? null
                                  : () => control(files, resume ? 'running' : 'paused'),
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
                                icon: gap != null
                                    ? Icons.hourglass_empty_rounded
                                    : Icons.insert_drive_file_rounded,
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
                          value: byCount && total > 0
                              ? completed / total
                              : percent ??
                                  (active.isEmpty || paused || remote ? 0 : null),
                          semanticsValue: byCount
                              ? '已完成 $completed / $total 项'
                              : null,
                          borderRadius: BorderRadius.circular(8),
                          minHeight: 4,
                          color: active.isEmpty && failed.isNotEmpty
                              ? scheme.error
                              : paused || remote
                              ? Colors.orange
                              : scheme.primary,
                        ),
                        const SizedBox(height: 6),
                        Text(
                          gap != null
                              ? status
                              : byCount
                              ? '已传 ${_bytes(bytes)} · $status'
                              : '${_bytes(bytes)} / ${size > 0 ? _bytes(size) : '未知大小'} · $status',
                          style: Theme.of(context).textTheme.bodySmall,
                        ),
                        if (blocked) const Text(_waitForPeer),
                        if (note.isNotEmpty && note != status && _live(primary))
                          Text(note),
                        if (fallback.isNotEmpty) Text('回退原因 · $fallback'),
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
          if (gapControl != null) _gapHeader(gapControl),
          if (groups.isNotEmpty || gapControl == null)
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
                  : groups.isEmpty && gapControl == null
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
          Column(
            children: [
              ListTile(
                contentPadding: EdgeInsets.zero,
                title: Text(outgoingLoaded ? '发出暂存 · ${outgoing.length}' : '发出暂存'),
                subtitle: const Text('手动刷新，列表变化不能证明已送达'),
                trailing: IconButton(
                  tooltip: '刷新发出暂存',
                  onPressed: fetching ? null : () => loadOutgoing(),
                  icon: const Icon(Icons.refresh),
                ),
              ),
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
                    onPressed: fetching || item['in_flight'] != false
                        ? null
                        : () => revoke(item),
                    child: Text(item['in_flight'] == true ? '领取中' : '撤回'),
                  ),
                ),
            ],
          ),
      ],
    );
  }
}
