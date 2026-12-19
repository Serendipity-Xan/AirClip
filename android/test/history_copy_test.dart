import 'dart:convert';

import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/history_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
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
