import 'package:airclip/main.dart';
import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:airclip/pages/history_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('AirClip v1.3 renders clean navigation shell and manual clipboard buttons',
      (WidgetTester tester) async {
    await tester.pumpWidget(const AirClipApp());
    await tester.pump();
    expect(find.text('首页'), findsOneWidget);
    expect(find.text('记录'), findsOneWidget);
    expect(find.text('设置'), findsOneWidget);
    expect(find.text('取电脑剪贴板'), findsOneWidget);
    expect(find.text('发手机剪贴板'), findsOneWidget);
    expect(find.text('图片 / 视频'), findsOneWidget);
    expect(find.text('任意文件'), findsOneWidget);
    expect(find.text('探测'), findsOneWidget);
  });

  testWidgets('DashboardPage probe button stays aligned without overflow on narrow 340px screen',
      (WidgetTester tester) async {
    tester.view.physicalSize = const Size(340, 760);
    tester.view.devicePixelRatio = 1.0;
    addTearDown(tester.view.resetPhysicalSize);
    addTearDown(tester.view.resetDevicePixelRatio);

    final cfg = AirClipConfig.empty().copyWith(
      token: 'test-token-123456',
      serverUrl: 'https://clip.example.com/airclip',
      deviceName: 'Xiaomi 14',
    );
    const dev = DeviceInfo(
      deviceId: 'win-1',
      name: 'Workstation-VeryLongDesktopName',
      platform: 'windows',
      online: true,
      lanAddrs: ['192.168.1.105:18443'],
      lanCertFp: 'fp',
      lastSeen: 1000,
      lanReachable: true,
      lanLatencyMs: 12,
      bestLanAddr: '192.168.1.105:18443',
    );

    await tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: DashboardPage(
            config: cfg,
            devices: const [dev],
            lastProbe: const ProbeSummary(
              vpsReachable: true,
              vpsLatencyMs: 185,
              vpsError: null,
              udpDiscoveredCount: 1,
              devices: [dev],
            ),
            probing: false,
            receiverState: const ReceiverState(
              running: true,
              wsConnected: true,
              lanAddr: '192.168.1.88:18443',
              lanPort: 18443,
            ),
            pullingClipboard: false,
            pushingClipboard: false,
            onProbe: () {},
            onPullClipboardFromPc: () {},
            onPushClipboardToPc: () {},
            onPinShortcutMenu: () {},
            onSelectDefaultTarget: (_) {},
            onPickMedia: () {},
            onPickFiles: () {},
            onOpenPairing: () {},
          ),
        ),
      ),
    );
    await tester.pump();
    expect(tester.takeException(), isNull);
    expect(find.text('探测'), findsOneWidget);
    expect(find.text('局域网直连'), findsOneWidget);
    expect(find.text('12ms'), findsOneWidget);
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
