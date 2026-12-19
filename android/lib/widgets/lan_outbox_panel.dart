import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../services/native_bridge.dart';
import 'fl_card.dart';

class LanOutboxPanel extends StatefulWidget {
  const LanOutboxPanel({
    super.key,
    required this.revision,
    required this.notify,
  });

  final int revision;
  final ValueChanged<String> notify;

  @override
  State<LanOutboxPanel> createState() => LanOutboxPanelState();
}

class LanOutboxPanelState extends State<LanOutboxPanel>
    with AutomaticKeepAliveClientMixin {
  List<LanOutboxCard> _cards = const [];
  final _busy = <String>{};
  bool _failed = false;
  int _request = 0;

  @override
  bool get wantKeepAlive => true;

  @override
  void initState() {
    super.initState();
    refresh();
  }

  @override
  void didUpdateWidget(LanOutboxPanel oldWidget) {
    super.didUpdateWidget(oldWidget);
    if (oldWidget.revision != widget.revision) {
      _cards = const [];
      refresh();
    }
  }

  // Refresh only reads the local ledger. Never treat it as a receipt query.
  Future<void> refresh() async {
    final request = ++_request;
    List<LanOutboxCard> cards = const [];
    var failed = false;
    try {
      cards = await NativeBridge.lanOutboxCards();
    } on MissingPluginException {
      // Old native host: no recovery actions, keep normal sending available.
    } catch (_) {
      failed = true;
    }
    if (!mounted || request != _request) return;
    setState(() {
      _cards = cards;
      _failed = failed;
    });
  }

  Future<bool> _confirmRemoval(LanOutboxCard card) async =>
      await showDialog<bool>(
        context: context,
        builder: (ctx) => AlertDialog(
          title: const Text('移除这批记录？'),
          content: Text('${card.title}\n移除后无法再核对或继续此批次，不会删除对方已收到的文件。'),
          actions: [
            TextButton(
              onPressed: () => Navigator.pop(ctx),
              child: const Text('取消'),
            ),
            FilledButton(
              onPressed: () => Navigator.pop(ctx, true),
              child: const Text('确认移除'),
            ),
          ],
        ),
      ) ??
      false;

  Future<void> _act(LanOutboxCard card, LanOutboxAction action) async {
    if (_busy.contains(card.id) || !_cards.contains(card)) return;
    if (action == LanOutboxAction.resumePartial &&
        (!card.canResume || !card.hasPartial)) {
      return;
    }
    if (action == LanOutboxAction.resume &&
        (!card.canResume || card.hasPartial)) {
      return;
    }
    final revision = widget.revision;
    setState(() => _busy.add(card.id));
    try {
      if (action == LanOutboxAction.remove && !await _confirmRemoval(card)) {
        return;
      }
      if (!mounted ||
          revision != widget.revision ||
          !_cards.any((c) => c.id == card.id)) {
        return;
      }
      String message;
      try {
        message = await NativeBridge.lanOutboxAction(card.id, action);
      } catch (_) {
        message = '操作结果不明，请先核对，不要重复发送';
      }
      if (!mounted || revision != widget.revision) return;
      widget.notify(message);
      await refresh();
    } finally {
      if (mounted) setState(() => _busy.remove(card.id));
    }
  }

  @override
  Widget build(BuildContext context) {
    super.build(context);
    if (_failed) {
      return TextButton(
        onPressed: refresh,
        child: const Text('局域网发送记录读取失败，点此重新读取'),
      );
    }
    if (_cards.isEmpty) return const SizedBox.shrink();
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        const SectionHeader(title: '中断的局域网发送'),
        const Text('只核对收件结果和断点，不发送文件。继续传输只补缺块和未发项，待确认项不会重发。'),
        const SizedBox(height: 8),
        for (final card in _cards) _buildCard(context, card),
      ],
    );
  }

  Widget _buildCard(BuildContext context, LanOutboxCard card) {
    final busy = _busy.contains(card.id);
    final text = Theme.of(context).textTheme;
    return Padding(
      key: ValueKey(card.id),
      padding: const EdgeInsets.only(bottom: 16),
      child: FlCard(
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Text(card.title, style: text.titleSmall),
            if (card.hint.isNotEmpty) ...[
              const SizedBox(height: 6),
              Text(card.hint, style: text.bodyMedium),
            ],
            const SizedBox(height: 8),
            for (final item in card.items.take(10))
              Text(item, style: text.bodyMedium),
            if (card.items.length > 10)
              ExpansionTile(
                tilePadding: EdgeInsets.zero,
                expandedCrossAxisAlignment: CrossAxisAlignment.stretch,
                title: Text('其余 ${card.items.length - 10} 项'),
                children: [for (final item in card.items.skip(10)) Text(item)],
              ),
            if (busy) const Text('正在处理…'),
            Wrap(
              spacing: 6,
              children: [
                FilledButton.tonal(
                  onPressed: busy
                      ? null
                      : () => _act(card, LanOutboxAction.check),
                  child: const Text('只核对'),
                ),
                if (card.canResume)
                  FilledButton(
                    onPressed: busy
                        ? null
                        : () => _act(
                            card,
                            card.hasPartial
                                ? LanOutboxAction.resumePartial
                                : LanOutboxAction.resume,
                          ),
                    child: Text(card.hasPartial ? '继续传输' : '只继续未发项'),
                  ),
                TextButton(
                  onPressed: busy
                      ? null
                      : () => _act(card, LanOutboxAction.remove),
                  child: const Text('移除记录'),
                ),
              ],
            ),
          ],
        ),
      ),
    );
  }
}
