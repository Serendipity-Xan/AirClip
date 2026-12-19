import 'package:flutter/material.dart';

import '../services/native_bridge.dart';
import 'fl_card.dart';
import 'history_swipe.dart';

class LanReceivePanel extends StatefulWidget {
  const LanReceivePanel({
    super.key,
    required this.rows,
    required this.onRemove,
    required this.onRemoveAll,
  });

  final List<LanReceiveSummary> rows;
  final ValueChanged<LanReceiveSummary> onRemove;
  final VoidCallback onRemoveAll;

  @override
  State<LanReceivePanel> createState() => _LanReceivePanelState();
}

class _LanReceivePanelState extends State<LanReceivePanel> {
  bool _expanded = false;

  @override
  Widget build(BuildContext context) {
    if (widget.rows.isEmpty) return const SizedBox.shrink();
    final theme = Theme.of(context);
    final colors = theme.colorScheme;
    final heading = FlCard(
      padding: const EdgeInsets.all(15),
      borderRadius: 20,
      onTap: () => setState(() => _expanded = !_expanded),
      child: Row(
        children: [
          SizedBox(
            width: 50,
            height: 50,
            child: Stack(
              children: [
                for (int layer = 2; layer >= 0; layer--)
                  Positioned(
                    left: layer * 4.0,
                    bottom: layer * 4.0,
                    child: Container(
                      width: 42,
                      height: 42,
                      decoration: BoxDecoration(
                        color: Color.alphaBlend(
                          colors.primary.withValues(alpha: .24 - layer * .07),
                          colors.surface,
                        ),
                        borderRadius: BorderRadius.circular(13),
                        border: Border.all(color: colors.surfaceContainerLow),
                      ),
                      child: layer == 0
                          ? Icon(Icons.fact_check_outlined, color: colors.primary)
                          : null,
                    ),
                  ),
              ],
            ),
          ),
          const SizedBox(width: 12),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text('待核实 · ${widget.rows.length} 批',
                    style: theme.textTheme.titleSmall),
                const SizedBox(height: 3),
                Text('局域网接收记录', style: theme.textTheme.bodySmall),
              ],
            ),
          ),
          Text(_expanded ? '收起' : '展开', style: TextStyle(color: colors.primary)),
          Icon(_expanded ? Icons.expand_less : Icons.expand_more,
              color: colors.primary),
        ],
      ),
    );
    return Padding(
      padding: const EdgeInsets.only(bottom: 16),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          if (_expanded) heading else HistorySwipe(
            key: ValueKey(widget.rows.map((r) => r.historyId).join()),
            all: true,
            onRemove: widget.onRemoveAll,
            child: heading,
          ),
          if (_expanded)
            for (final row in widget.rows)
              Padding(
                key: ValueKey(row.historyId),
                padding: const EdgeInsets.only(top: 10),
                child: HistorySwipe(
                  onRemove: () => widget.onRemove(row),
                  child: FlCard(
                    padding: const EdgeInsets.all(15),
                    borderRadius: 20,
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text('批次 ${row.key} · 共 ${row.total} 项',
                            style: theme.textTheme.labelLarge),
                        const SizedBox(height: 4),
                        Text('已保存 ${row.saved} · 待核实 ${row.pending} · '
                            '无记录 ${row.total - row.saved - row.pending - row.failed}'),
                        if (row.failed > 0)
                          Text('失败 ${row.failed} · ${row.reason}',
                              style: TextStyle(color: colors.error)),
                        if (row.unconfirmed || row.cancelled)
                          Text(row.unconfirmed ? '取消未确认' : '已取消',
                              style: theme.textTheme.bodySmall),
                      ],
                    ),
                  ),
                ),
              ),
        ],
      ),
    );
  }
}
