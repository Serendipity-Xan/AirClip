import 'dart:convert';

import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/history_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  for (final outcome in ['complete', 'short', 'unavailable']) {
    testWidgets('Dev19 仅点击后读取全文，失败不复制预览 $outcome', (tester) async {
      final messenger =
          TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
      const channel = MethodChannel('com.airclip/native');
      final id = 'a' * 32;
      final preview = ' \t${'甲' * 3998}';
      final body = '$preview\r\n😀尾行  ';
      var calls = 0;
      messenger.setMockMethodCallHandler(channel, (call) async {
        if (call.method == 'lanReceiveSummaries') return [];
        expect(call.method, 'getHistoryText');
        expect(call.arguments, {'history_id': id});
        calls++;
        if (outcome == 'unavailable') throw PlatformException(code: 'history');
        return outcome == 'short' ? preview : body;
      });
      addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
      final record = TransferRecord.fromMap({
        'history_id': id,
        'primary_kind': 'text',
        'route': 'lan',
        'summary': '合成摘要',
        'text_preview': preview,
        'has_full_text': true,
        'total_bytes': utf8.encode(body).length,
      });
      String? copied;
      await tester.pumpWidget(
        MaterialApp(
          home: HistoryPage(
            records: [record],
            onRefresh: () async {},
            onRemoved: (_) {},
            onCopyText: (text) => copied = text,
            onOpenUri: (_, _, _) {},
          ),
        ),
      );
      await tester.pumpAndSettle();
      expect(calls, 0);
      expect(find.text('文本已截断，仅可复制预览'), findsNothing);
      await tester.tap(find.text('合成摘要'));
      await tester.pumpAndSettle();
      expect(calls, 1);
      expect(copied, outcome == 'complete' ? body : null);
      expect(
        find.text('正文已过期、已移除或无法读取'),
        outcome == 'complete' ? findsNothing : findsOneWidget,
      );
    });
  }

  for (final (preview, tail) in [
    (' \t甲😀\r\n ', ''),
    (' \t\r\n ', ''),
    (' ${'甲' * 3998}\n', '尾'),
  ]) {
    testWidgets('历史复制保留空白，预览长度 ${preview.length}，缺失 ${tail.length}', (
      tester,
    ) async {
      final record = TransferRecord.fromMap({
        'primary_kind': 'text',
        'direction': 'received',
        'route': 'lan',
        'summary': '合成摘要',
        'text_preview': preview,
        'total_bytes': utf8.encode(preview + tail).length,
      });
      String? copied;
      await tester.pumpWidget(
        MaterialApp(
          home: HistoryPage(
            records: [record],
            onRefresh: () async {},
            onRemoved: (_) {},
            onCopyText: (text) => copied = text,
            onOpenUri: (_, _, _) {},
          ),
        ),
      );
      await tester.tap(find.text('已接收'));
      await tester.pumpAndSettle();
      expect(
        find.text('文本已截断，仅可复制预览'),
        tail.isEmpty ? findsNothing : findsOneWidget,
      );
      await tester.tap(find.text('合成摘要'));
      await tester.pumpAndSettle();
      expect(copied, preview);
    });
  }
}
