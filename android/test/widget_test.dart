import 'package:airclip/main.dart';
import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/history_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('AirClip v1.1 renders navigation shell and dashboard controls',
      (WidgetTester tester) async {
    await tester.pumpWidget(const AirClipApp());
    await tester.pump();
    expect(find.text('仪表盘'), findsOneWidget);
    expect(find.text('传输记录'), findsOneWidget);
    expect(find.text('设置'), findsOneWidget);
    expect(find.text('实时接收与同步'), findsOneWidget);
    expect(find.text('省电休眠中 · 可选开启'), findsOneWidget);
    expect(find.text('剪贴板同步已关'), findsOneWidget);
  });

  testWidgets('HistoryPage filters sent and received items with clipboard chip',
      (WidgetTester tester) async {
    final now = DateTime.now().millisecondsSinceEpoch;
    final records = [
      TransferRecord(
        id: 'tx_1',
        timestamp: now,
        targetId: 'win-1',
        targetName: 'My-PC',
        route: 'lan',
        fileCount: 1,
        totalBytes: 12,
        primaryKind: 'text',
        summary: 'Sent clip',
        error: null,
        durationMs: 35,
        direction: 'sent',
        syncSource: 'clipboard',
        textPreview: 'Sent clip body',
      ),
      TransferRecord(
        id: 'tx_p2p',
        timestamp: now - 500,
        targetId: 'win-1',
        targetName: 'My-PC',
        route: 'p2p',
        fileCount: 3,
        totalBytes: 12 * 1024 * 1024,
        primaryKind: 'video',
        summary: '3 个视频 (clip.mp4 等)',
        error: null,
        durationMs: 1100,
        direction: 'sent',
        syncSource: 'share',
      ),
      TransferRecord(
        id: 'rx_1',
        timestamp: now - 1000,
        targetId: 'win-1',
        targetName: 'My-PC',
        route: 'offline',
        fileCount: 1,
        totalBytes: 2048,
        primaryKind: 'image',
        summary: 'photo.png',
        error: null,
        durationMs: 80,
        direction: 'received',
        syncSource: 'share',
        savedUri: 'content://media/external/images/media/42',
      ),
    ];

    String? copied;
    String? openedUri;

    await tester.pumpWidget(
      MaterialApp(
        home: HistoryPage(
          records: records,
          onRefresh: () async {},
          onClear: () {},
          onCopyText: (t) => copied = t,
          onOpenUri: (uri, _) => openedUri = uri,
        ),
      ),
    );
    await tester.pump();

    expect(find.text('全部'), findsOneWidget);
    expect(find.text('已发送'), findsOneWidget);
    expect(find.text('已接收'), findsOneWidget);
    expect(find.text('剪贴板'), findsOneWidget);
    expect(find.text('P2P 国内直连'), findsOneWidget);
    expect(find.byIcon(Icons.bolt_rounded), findsWidgets);
    expect(find.text('photo.png'), findsOneWidget);

    await tester.tap(find.text('Sent clip body'));
    await tester.pump();
    expect(copied, 'Sent clip body');

    await tester.tap(find.text('已接收'));
    await tester.pump();
    expect(find.text('Sent clip body'), findsNothing);
    expect(find.text('photo.png'), findsOneWidget);

    await tester.tap(find.text('photo.png'));
    await tester.pump();
    expect(openedUri, 'content://media/external/images/media/42');
  });
}
