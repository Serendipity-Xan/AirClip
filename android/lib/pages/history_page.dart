import 'dart:convert';

import 'package:flutter/material.dart';

import '../models/airclip_models.dart';
import '../services/native_bridge.dart';
import '../theme/airclip_theme.dart';
import '../widgets/fl_card.dart';
import '../widgets/history_swipe.dart';
import '../widgets/lan_receive_panel.dart';
import '../widgets/transfer_tasks.dart';

enum _HistoryFilter { live, sent, received }

class HistoryPage extends StatefulWidget {
  const HistoryPage({
    super.key,
    required this.records,
    this.visible = true,
    this.revision = 0,
    this.showLanReceipts = true,
    this.activeBatches = 0,
    required this.onRefresh,
    required this.onRemoved,
    required this.onCopyText,
    required this.onOpenUri,
  });

  final bool visible;
  final int revision;
  final bool showLanReceipts;
  final int activeBatches;
  final List<TransferRecord> records;
  final Future<void> Function() onRefresh;
  final ValueChanged<Set<String>> onRemoved;
  final ValueChanged<String> onCopyText;
  final void Function(String uri, String kind, String filename) onOpenUri;

  @override
  State<HistoryPage> createState() => _HistoryPageState();
}

class _HistoryPageState extends State<HistoryPage> with WidgetsBindingObserver {
  _HistoryFilter _last = _HistoryFilter.sent;
  late _HistoryFilter _filter;
  int _request = 0;
  bool _busy = false;
  bool _reading = false;
  bool _readFailed = false;
  List<LanReceiveSummary> _receipts = const [];

  Future<void> _readReceipts() async {
    final request = ++_request;
    _reading = false;
    _readFailed = false;
    if (!widget.visible ||
        !widget.showLanReceipts ||
        _filter != _HistoryFilter.received) {
      return;
    }
    _reading = true;
    List<LanReceiveSummary> rows;
    var failed = false;
    try {
      rows = await NativeBridge.lanReceiveSummaries();
    } catch (_) {
      failed = true;
      rows = const [];
    }
    if (mounted && request == _request) {
      setState(() {
        _receipts = rows;
        _reading = false;
        _readFailed = failed;
      });
    }
  }

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _filter = widget.activeBatches > 0 ? _HistoryFilter.live : _last;
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.resumed) {
      _readReceipts();
    } else if (state == AppLifecycleState.paused) {
      _request++;
      if (_receipts.isNotEmpty) setState(() => _receipts = const []);
    }
  }

  @override
  void didUpdateWidget(HistoryPage oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (widget.visible && !oldWidget.visible) {
      _filter = widget.activeBatches > 0 ? _HistoryFilter.live : _last;
    }
    if (oldWidget.visible != widget.visible ||
        oldWidget.revision != widget.revision ||
        oldWidget.showLanReceipts != widget.showLanReceipts ||
        oldWidget.activeBatches != widget.activeBatches) {
      _receipts = const [];
      _readReceipts();
    }
  }

  List<TransferRecord> get _filteredRecords => switch (_filter) {
    _HistoryFilter.live => const [],
    _HistoryFilter.sent => widget.records.where((r) => !r.isReceived).toList(),
    _HistoryFilter.received =>
      widget.records.where((r) => r.isReceived).toList(),
  };

  String _dateGroupLabel(DateTime dt) {
    final now = DateTime.now();
    final today = DateTime(now.year, now.month, now.day);
    final target = DateTime(dt.year, dt.month, dt.day);
    final diff = today.difference(target).inDays;
    if (diff == 0) return '今天';
    if (diff == 1) return '昨天';
    final m = dt.month.toString().padLeft(2, '0');
    final d = dt.day.toString().padLeft(2, '0');
    return '${dt.year}-$m-$d';
  }

  String _formatClock(DateTime dt) {
    final h = dt.hour.toString().padLeft(2, '0');
    final m = dt.minute.toString().padLeft(2, '0');
    return '$h:$m';
  }

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final filtered = _filteredRecords;

    return Scaffold(
      backgroundColor: Colors.transparent,
      appBar: AppBar(
        title: const Text('传输记录'),
        actions: [
          if (_filter != _HistoryFilter.live &&
              (filtered.isNotEmpty || _receipts.isNotEmpty))
            TextButton.icon(
              onPressed: _busy || _reading ? null : () => _confirmClear(context),
              icon: const Icon(Icons.delete_sweep_rounded, size: 18),
              label: const Text('清空'),
            ),
          const SizedBox(width: 6),
        ],
      ),
      body: Column(
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(16, 2, 16, 10),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                SizedBox(
                  width: double.infinity,
                  child: SegmentedButton<_HistoryFilter>(
                    showSelectedIcon: false,
                    segments: const [
                      ButtonSegment<_HistoryFilter>(
                        value: _HistoryFilter.live,
                        label: FittedBox(child: Text('正在传输')),
                      ),
                      ButtonSegment<_HistoryFilter>(
                        value: _HistoryFilter.sent,
                        label: Text('已发送'),
                      ),
                      ButtonSegment<_HistoryFilter>(
                        value: _HistoryFilter.received,
                        label: Text('已接收'),
                      ),
                    ],
                    selected: {_filter},
                    onSelectionChanged: (set) {
                      if (set.isNotEmpty) {
                        setState(() {
                          _filter = set.first;
                          _receipts = const [];
                          _readReceipts();
                          if (_filter != _HistoryFilter.live) _last = _filter;
                        });
                      }
                    },
                  ),
                ),
                if (_readFailed && _filter == _HistoryFilter.received)
                  TextButton(
                    onPressed: _readReceipts,
                    child: const Text('无法读取待核实记录，点击重试'),
                  ),
                if (filtered.isNotEmpty) ...[
                  const SizedBox(height: 8),
                  _buildRouteSummaryBar(filtered),
                ],
              ],
            ),
          ),
          Expanded(
            child: RefreshIndicator(
              onRefresh: () async {
                await widget.onRefresh();
                if (mounted) await _readReceipts();
              },
              child: _filter == _HistoryFilter.live
                  ? ListView(
                      padding: const EdgeInsets.fromLTRB(16, 0, 16, 116),
                      physics: const AlwaysScrollableScrollPhysics(),
                      children: [if (widget.visible) const TransferTasks()],
                    )
                  : filtered.isEmpty && _receipts.isEmpty
                  ? ListView(
                      physics: const AlwaysScrollableScrollPhysics(),
                      padding: const EdgeInsets.fromLTRB(24, 24, 24, 116),
                      children: [
                        const SizedBox(height: 64),
                        Center(
                          child: Column(
                            children: [
                              Container(
                                width: 64,
                                height: 64,
                                decoration: BoxDecoration(
                                  color: scheme.surfaceContainerHigh,
                                  borderRadius: BorderRadius.circular(22),
                                ),
                                child: Icon(
                                  Icons.history_rounded,
                                  size: 32,
                                  color: scheme.onSurfaceVariant,
                                ),
                              ),
                              const SizedBox(height: 16),
                              Text(
                                _emptyHeadline(),
                                style: TextStyle(
                                  fontSize: 16,
                                  fontWeight: FontWeight.w700,
                                  color: scheme.onSurface,
                                ),
                              ),
                              const SizedBox(height: 6),
                              Text(
                                _emptyDetail(),
                                textAlign: TextAlign.center,
                                style: TextStyle(
                                  fontSize: 13,
                                  height: 1.5,
                                  color: scheme.onSurfaceVariant,
                                ),
                              ),
                            ],
                          ),
                        ),
                      ],
                    )
                  : _buildGroupedList(context, filtered),
            ),
          ),
        ],
      ),
    );
  }

  Widget _buildRouteSummaryBar(List<TransferRecord> items) {
    final lanCount = items.where((r) => r.route == 'lan').length;
    final p2pCount = items.where((r) => r.route == 'p2p').length;
    final streamCount = items.where((r) => r.route == 'stream').length;
    final offlineCount = items.where((r) => r.route == 'offline').length;

    final pills = <Widget>[];
    if (lanCount > 0) {
      pills.add(
        StatusPill(
          label: '局域网 $lanCount',
          color: AirClipTheme.lanGreen,
          icon: Icons.wifi_rounded,
          compact: true,
        ),
      );
    }
    if (p2pCount > 0) {
      pills.add(
        StatusPill(
          label: 'P2P 国内直连 $p2pCount',
          color: AirClipTheme.p2pTeal,
          icon: Icons.bolt_rounded,
          compact: true,
        ),
      );
    }
    if (streamCount > 0) {
      pills.add(
        StatusPill(
          label: '公网流式 $streamCount',
          color: AirClipTheme.relayBlue,
          icon: Icons.cloud_done_rounded,
          compact: true,
        ),
      );
    }
    if (offlineCount > 0) {
      pills.add(
        StatusPill(
          label: '离线暂存 $offlineCount',
          color: AirClipTheme.offlineAmber,
          icon: Icons.inventory_2_rounded,
          compact: true,
        ),
      );
    }
    if (pills.isEmpty) return const SizedBox.shrink();
    return Wrap(spacing: 6, runSpacing: 6, children: pills);
  }

  String _emptyHeadline() => switch (_filter) {
    _HistoryFilter.live => '暂无正在传输的任务',
    _HistoryFilter.sent => '暂无已发送记录',
    _HistoryFilter.received => '暂无已接收记录',
  };

  String _emptyDetail() => switch (_filter) {
    _HistoryFilter.received => '从其他设备接收剪贴板、图片或文件后\n接收到的内容会按类型自动归档并显示在这里',
    _ => '从相册、截图或文件管理器点击「分享 → AirClip」\n发送与接收记录会实时同步到这里',
  };

  Widget _buildGroupedList(BuildContext context, List<TransferRecord> items) {
    final grouped = <String, List<TransferRecord>>{};
    for (final r in items) {
      final key = _dateGroupLabel(r.dateTime);
      grouped.putIfAbsent(key, () => []).add(r);
    }

    // Flatten into lightweight rows so ListView.builder only builds visible cards.
    final rows = <_HistoryRow>[];
    grouped.forEach((groupTitle, groupItems) {
      rows.add(_HistoryRow.header('$groupTitle · ${groupItems.length} 条'));
      for (var i = 0; i < groupItems.length; i++) {
        rows.add(
          _HistoryRow.item(
            groupItems[i],
            bottomGap: i == groupItems.length - 1 ? 18 : 10,
          ),
        );
      }
    });

    return ListView.builder(
      padding: const EdgeInsets.fromLTRB(16, 2, 16, 116),
      physics: const AlwaysScrollableScrollPhysics(),
      itemCount: rows.length + (_receipts.isEmpty ? 0 : 1),
      itemBuilder: (context, index) {
        if (index == 0 && _receipts.isNotEmpty) {
          return LanReceivePanel(
            rows: _receipts,
            onRemove: (row) => _remove(true, const {}, {row.historyId}),
            onRemoveAll: _confirmStack,
          );
        }
        final row = rows[_receipts.isEmpty ? index : index - 1];
        if (row.headerTitle != null) {
          return SectionHeader(title: row.headerTitle!);
        }
        final item = row.record!;
        return RepaintBoundary(
          child: Padding(
            padding: EdgeInsets.only(bottom: row.bottomGap),
            child: HistorySwipe(
              key: ValueKey(item.historyId),
              onRemove: () => _remove(item.isReceived, {item.historyId}, const {}),
              child: _HistoryItemCard(
                record: item,
                timeLabel: _formatClock(item.dateTime),
                onCopyText: widget.onCopyText,
                onOpenUri: widget.onOpenUri,
              ),
            ),
          ),
        );
      },
    );
  }

  Future<void> _remove(
    bool received,
    Set<String> records,
    Set<String> batches,
  ) async {
    if (_busy) return;
    setState(() => _busy = true);
    try {
      await NativeBridge.removeHistory(
        received: received,
        records: records.toList(),
        batches: batches.toList(),
      );
      if (!mounted) return;
      widget.onRemoved(records);
      setState(() {
        _receipts = _receipts.where((r) => !batches.contains(r.historyId)).toList();
      });
    } catch (_) {
      if (!mounted) return;
      ScaffoldMessenger.of(context).showSnackBar(
        const SnackBar(content: Text('记录已变化或未能保存，请刷新后重试')),
      );
    } finally {
      if (mounted) {
        setState(() => _busy = false);
        _readReceipts();
      }
    }
  }

  Future<void> _confirmStack() async {
    final ids = _receipts.map((r) => r.historyId).toSet();
    if (_busy || ids.isEmpty) return;
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text('移除这 ${ids.length} 批记录？'),
        content: const Text('已保存的文件会保留'),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx, false),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(ctx, true),
            child: const Text('全部移除'),
          ),
        ],
      ),
    );
    if (mounted && confirmed == true) await _remove(true, const {}, ids);
  }

  Future<void> _confirmClear(BuildContext context) async {
    if (_filter == _HistoryFilter.live || _busy || _reading) return;
    if (_readFailed && _filter == _HistoryFilter.received) {
      await _readReceipts();
      return;
    }
    final received = _filter == _HistoryFilter.received;
    final label = received ? '已接收' : '已发送';
    final records = _filteredRecords.map((r) => r.historyId).toSet();
    final batches = _receipts.map((r) => r.historyId).toSet();
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: Text('清空$label记录？'),
        content: Text(batches.isEmpty
            ? '仅移除本机的$label记录，已保存的文件会保留。'
            : '包含 ${batches.length} 批待核实记录，已保存的文件会保留。'),
        actions: [
          TextButton(
            onPressed: () => Navigator.pop(ctx, false),
            child: const Text('取消'),
          ),
          FilledButton(
            onPressed: () => Navigator.pop(ctx, true),
            child: const Text('确认清空'),
          ),
        ],
      ),
    );
    if (mounted && confirmed == true) await _remove(received, records, batches);
  }
}

class _HistoryRow {
  const _HistoryRow.header(this.headerTitle) : record = null, bottomGap = 0;

  const _HistoryRow.item(this.record, {required this.bottomGap})
    : headerTitle = null;

  final String? headerTitle;
  final TransferRecord? record;
  final double bottomGap;
}

class _HistoryItemCard extends StatelessWidget {
  const _HistoryItemCard({
    required this.record,
    required this.timeLabel,
    required this.onCopyText,
    required this.onOpenUri,
  });

  final TransferRecord record;
  final String timeLabel;
  final ValueChanged<String> onCopyText;
  final void Function(String uri, String kind, String filename) onOpenUri;

  (Color, IconData) _routeMeta() => switch (record.route) {
    'lan' => (AirClipTheme.lanGreen, Icons.wifi_rounded),
    'p2p' => (AirClipTheme.p2pTeal, Icons.bolt_rounded),
    'stream' => (AirClipTheme.relayBlue, Icons.cloud_done_rounded),
    'offline' => (AirClipTheme.offlineAmber, Icons.inventory_2_rounded),
    _ when record.route != 'failed' && record.error == null => (
      AirClipTheme.lanGreen,
      Icons.check_circle_outline,
    ),
    _ => (AirClipTheme.errorRed, Icons.error_outline_rounded),
  };

  IconData _kindIcon() => switch (record.primaryKind) {
    'image' => Icons.image_rounded,
    'video' => Icons.movie_rounded,
    'text' => Icons.notes_rounded,
    _ => Icons.insert_drive_file_rounded,
  };

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final isDark = Theme.of(context).brightness == Brightness.dark;
    final (routeColor, routeIcon) = _routeMeta();

    final isText = record.primaryKind == 'text';
    final copyableText = record.textPreview ?? record.summary;
    final previewOnly = isText &&
        !record.hasFullText &&
        copyableText.isNotEmpty &&
        (record.textPreview == null ||
            utf8.encode(copyableText).length != record.totalBytes);
    final canOpenUri =
        !isText && record.savedUri != null && record.savedUri!.isNotEmpty;

    VoidCallback? cardTap;
    if (isText && copyableText.isNotEmpty) {
      cardTap = () async {
        if (!record.hasFullText) {
          onCopyText(copyableText);
          return;
        }
        String? body;
        try {
          body = await NativeBridge.getHistoryText(record.historyId);
        } on Exception {
          // A removed, expired or unreadable body must never fall back to its preview.
        }
        if (!context.mounted) return;
        if (body == null || utf8.encode(body).length != record.totalBytes) {
          ScaffoldMessenger.of(context).showSnackBar(
            const SnackBar(content: Text('正文已过期、已移除或无法读取')),
          );
          return;
        }
        onCopyText(body);
      };
    } else if (canOpenUri) {
      cardTap = () =>
          onOpenUri(record.savedUri!, record.primaryKind, record.summary);
    }

    final peerPrefix = record.isReceived ? '来自' : '发往';

    return FlCard(
      padding: const EdgeInsets.all(15),
      borderRadius: 20,
      onTap: cardTap,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              TransferFileIcon(
                sending: !record.isReceived,
                icon: _kindIcon(),
                color: routeColor,
              ),
              const SizedBox(width: 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(
                      record.summary.isEmpty ? '未命名传输' : record.summary,
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: 14.5,
                        fontWeight: FontWeight.w700,
                        color: scheme.onSurface,
                      ),
                    ),
                    const SizedBox(height: 3),
                    Text(
                      '$peerPrefix ${record.targetName} · ${record.fileCount} 项 · ${formatBytes(record.totalBytes)}',
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: TextStyle(
                        fontSize: 12,
                        color: scheme.onSurfaceVariant,
                      ),
                    ),
                    const SizedBox(height: 7),
                    Wrap(
                      spacing: 6,
                      runSpacing: 6,
                      crossAxisAlignment: WrapCrossAlignment.center,
                      children: [
                        StatusPill(
                          label: record.routeDisplayLabel,
                          color: routeColor,
                          icon: routeIcon,
                          compact: true,
                        ),
                        if (record.isClipboard)
                          const StatusPill(
                            label: '剪贴板',
                            color: AirClipTheme.clipboardPurple,
                            icon: Icons.content_paste_rounded,
                            compact: true,
                          ),
                        Text(
                          '$timeLabel · ${formatDuration(record.durationMs)}',
                          style: TextStyle(
                            fontSize: 11,
                            color: scheme.onSurfaceVariant,
                          ),
                        ),
                      ],
                    ),
                  ],
                ),
              ),
              if (canOpenUri)
                Padding(
                  padding: const EdgeInsets.only(left: 6, top: 2),
                  child: Icon(
                    Icons.open_in_new_rounded,
                    size: 18,
                    color: scheme.primary,
                  ),
                )
              else if (isText && copyableText.isNotEmpty)
                Padding(
                  padding: const EdgeInsets.only(left: 6, top: 2),
                  child: Icon(
                    Icons.copy_rounded,
                    size: 17,
                    color: scheme.onSurfaceVariant,
                  ),
                ),
            ],
          ),
          if (previewOnly) ...[
            const SizedBox(height: 8),
            Text(
              record.textPreview == null
                  ? '未保存正文，仅可复制摘要'
                  : '文本已截断，仅可复制预览',
              style: TextStyle(color: scheme.primary, fontSize: 12),
            ),
          ],
          if (isText && copyableText.isNotEmpty) ...[
            const SizedBox(height: 10),
            Container(
              width: double.infinity,
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 9),
              decoration: BoxDecoration(
                color: scheme.surfaceContainerHighest.withValues(
                  alpha: isDark ? 0.42 : 0.55,
                ),
                borderRadius: BorderRadius.circular(12),
              ),
              child: Text(
                copyableText,
                maxLines: 2,
                overflow: TextOverflow.ellipsis,
                style: TextStyle(
                  fontSize: 12.5,
                  height: 1.4,
                  color: scheme.onSurface.withValues(alpha: 0.88),
                ),
              ),
            ),
          ],
          if (record.fallback?.isNotEmpty == true) ...[
            const SizedBox(height: 8),
            Text(record.fallback!, style: Theme.of(context).textTheme.bodySmall),
          ],
          if (record.error != null) ...[
            const SizedBox(height: 10),
            Container(
              width: double.infinity,
              padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 8),
              decoration: BoxDecoration(
                color: AirClipTheme.errorRed.withValues(
                  alpha: isDark ? 0.16 : 0.08,
                ),
                borderRadius: BorderRadius.circular(12),
              ),
              child: Text(
                record.error!,
                style: const TextStyle(
                  fontSize: 12,
                  color: AirClipTheme.errorRed,
                  height: 1.35,
                ),
              ),
            ),
          ],
        ],
      ),
    );
  }
}
