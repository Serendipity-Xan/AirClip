import 'package:airclip/main.dart';
import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:airclip/pages/history_page.dart';
import 'package:airclip/pages/settings_page.dart';
import 'package:airclip/theme/airclip_theme.dart';
import 'package:airclip/widgets/transfer_progress_banner.dart';
import 'package:flutter/services.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('Home messages use the theme above navigation for 1.5 seconds', (
    tester,
  ) async {
    await tester.pumpWidget(const AirClipApp());
    await tester.pump();
    await tester.tap(find.text('探测'));
    await tester.pump();
    final notice = find.textContaining('请先在「设置 → 本机与设备」扫码');
    expect(notice, findsOneWidget);
    expect(
      tester.getBottomLeft(notice).dy,
      lessThan(tester.getTopLeft(find.text('传输')).dy),
    );
    final material = tester.widget<Material>(
      find.ancestor(of: notice, matching: find.byType(Material)).first,
    );
    expect(
      material.color,
      Theme.of(tester.element(notice)).colorScheme.primaryContainer,
    );
    await tester.pump(const Duration(milliseconds: 1501));
    await tester.pump();
    expect(notice, findsNothing);
  });
  testWidgets(
    'Live tab has one receiving batch, not duplicated under history',
    (tester) async {
      const channel = MethodChannel('com.airclip/native');
      final messenger =
          TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
      messenger.setMockMethodCallHandler(
        channel,
        (c) async => c.method == 'transferTasks'
            ? [
                {
                  'batch': 'one',
                  'id': 'one:0',
                  'size': 100,
                  'bytes': 35,
                  'name': 'image.png',
                  'sending': false,
                  'total': 1,
                  'peer': 'PC',
                  'route': 'lan',
                  'state': 'running',
                },
              ]
            : [],
      );
      addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
      tester.view.physicalSize = const Size(340, 760);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.resetPhysicalSize);
      addTearDown(tester.view.resetDevicePixelRatio);
      await tester.pumpWidget(
        MaterialApp(
          home: HistoryPage(
            records: const [],
            activeBatches: 1,
            onRefresh: () async {},
            onRemoved: (_) {},
            onCopyText: (_) {},
            onOpenUri: (_, _, _) {},
          ),
        ),
      );
      await tester.pump();
      expect(find.text('正在传输'), findsOneWidget);
      expect(find.text('35%'), findsOneWidget);
      expect(find.byIcon(Icons.arrow_downward_rounded), findsOneWidget);
      await tester.tap(find.text('已接收'));
      await tester.pump();
      expect(find.text('image.png'), findsNothing);
      expect(tester.takeException(), isNull);
    },
  );
  testWidgets(
    'AirClip v1.3 renders clean navigation shell and manual clipboard buttons',
    (WidgetTester tester) async {
      await tester.pumpWidget(const AirClipApp());
      await tester.pump();
      expect(find.text('首页'), findsOneWidget);
      expect(find.text('传输'), findsOneWidget);
      expect(find.text('设置'), findsOneWidget);
      expect(find.text('拉取剪贴板'), findsOneWidget);
      expect(find.text('从其他设备拉取'), findsOneWidget);
      expect(find.text('发手机剪贴板'), findsOneWidget);
      expect(find.text('图片 / 视频'), findsOneWidget);
      expect(find.text('任意文件'), findsOneWidget);
      expect(find.text('探测'), findsOneWidget);
    },
  );

  testWidgets(
    'DashboardPage probe button stays aligned without overflow on narrow 340px screen',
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
              onPullClipboard: () {},
              onPushClipboardToPc: () {},
              onPinShortcutMenu: () {},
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
      expect(find.text('局域网直连'), findsAtLeastNWidgets(1));
      expect(find.textContaining('公网中转'), findsOneWidget);
      expect(find.text('12ms'), findsOneWidget);
    },
  );

  testWidgets(
    'HistoryPage filters sent and received items with clipboard chip',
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
            onRemoved: (_) {},
            onCopyText: (t) => copied = t,
            onOpenUri: (uri, _, __) => openedUri = uri,
          ),
        ),
      );
      await tester.pump();

      expect(find.text('正在传输'), findsOneWidget);
      expect(find.text('全部'), findsNothing);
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
    },
  );

  testWidgets(
    'SettingsPage uses FlClash-style grouped list and opens subpages',
    (WidgetTester tester) async {
      const channel = MethodChannel('com.airclip/native');
      final messenger = tester.binding.defaultBinaryMessenger;
      messenger.setMockMethodCallHandler(channel, (call) async {
        if (call.method == 'managedDevices') return <Object>[];
        return null;
      });
      addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
      final cfg = AirClipConfig.empty().copyWith(
        token: 'test-token',
        serverUrl: 'https://clip.example.com/airclip',
        deviceName: 'Xiaomi 15',
      );
      await tester.pumpWidget(
        MaterialApp(
          theme: AirClipTheme.build(cfg.seedColor, Brightness.light),
          home: SettingsPage(
            config: cfg,
            hasNotificationPermission: true,
            serverBufferConfig: const ServerBufferConfig(
              ok: true,
              maxOfflineMb: 120,
            ),
            savingServerBuffer: false,
            onSaveDeviceName: (_) async {},
            onSaveServerSettings:
                ({required serverUrl, required token}) async {},
            onSaveVpsBufferMb: (_, ttl) async {},
            onScanQr: () {},
            onPastePairingUri: () {},
            onPinShortcut: (_) {},
            onChangeThemeMode: (_) {},
            onChangeSeedColor: (_) {},
            onChoosePinnedDevice: () {},
            onToggleExcludeFromRecents: (_) {},
            onChangeLanTimeout: (_) {},
            onChangeRelayMaxThreads: (_) {},
            onRequestNotificationPermission: () {},
          ),
        ),
      );
      await tester.pump();

      for (final category in [
        '本机与设备',
        '网络与传输',
        '剪贴板',
        '系统与权限',
        '通知与外观',
        '关于',
      ]) {
        expect(find.text(category), findsOneWidget);
      }
      expect(find.textContaining('已配对 · Xiaomi 15'), findsOneWidget);
      expect(find.textContaining('test-token'), findsNothing);
      expect(find.textContaining('后台保持在线'), findsNothing);
      expect(find.text('置顶设备'), findsNothing);
      // Top-level settings should not sprawl inline TextFields
      expect(find.byType(TextField), findsNothing);

      await tester.tap(find.text('本机与设备'));
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 80));
      final subpage = find.ancestor(
        of: find.byType(BackButton),
        matching: find.byType(Scaffold),
      );
      final width = tester.getSize(subpage).width;
      final initialX = tester.getTopLeft(subpage).dx;
      // At 80 ms more than half the slide should still be ahead of us.
      expect(initialX, inExclusiveRange(width * 0.04, width * 0.08));
      await tester.pump(const Duration(milliseconds: 80));
      expect(tester.getTopLeft(subpage).dx, inExclusiveRange(0, initialX));
      await tester.pump(const Duration(milliseconds: 100));
      expect(tester.getTopLeft(subpage).dx, inExclusiveRange(0, width * 0.02));
      expect(
        find.ancestor(
          of: subpage,
          matching: find.byType(DecoratedBoxTransition),
        ),
        findsNothing,
      );
      await tester.pumpAndSettle();
      expect(tester.getTopLeft(subpage).dx, 0);
      expect(find.text('扫码配对'), findsOneWidget);
      expect(find.byType(TextField), findsOneWidget);
      expect(find.text('设备管理'), findsOneWidget);
      expect(find.text('暂无设备'), findsOneWidget);
      expect(find.text('置顶设备'), findsOneWidget);
      expect(find.text('共享密钥 (Token)'), findsNothing);

      // After crossing touch slop, the page should track the finger linearly.
      final drag = await tester.startGesture(const Offset(1, 200));
      await drag.moveBy(const Offset(30, 0));
      await tester.pump();
      final start = tester.getTopLeft(subpage).dx;
      await drag.moveBy(Offset(width * 0.25, 0));
      await tester.pump();
      expect(tester.getTopLeft(subpage).dx - start, closeTo(width * 0.25, 1));
      await drag.up();
      await tester.pumpAndSettle();
      expect(tester.getTopLeft(subpage).dx, 0);

      await tester.dragFrom(const Offset(1, 200), Offset(width * 0.8, 0));
      await tester.pumpAndSettle();
      expect(find.text('扫码配对'), findsNothing);
      expect(find.text('设置'), findsOneWidget);
    },
  );

  testWidgets(
    'TransferProgressBanner renders active transfer speed and percent',
    (WidgetTester tester) async {
      await tester.pumpWidget(
        const MaterialApp(
          home: Scaffold(
            body: TransferProgressBanner(
              progress: TransferProgress(
                active: true,
                transferId: 'tr_big',
                direction: 'sending',
                filename: 'movie_4k.mp4',
                fileIndex: 1,
                fileTotal: 2,
                bytesDone: 50 * 1024 * 1024,
                bytesTotal: 100 * 1024 * 1024,
                speedBps: 25 * 1024 * 1024,
                route: 'lan',
                peerName: 'Workstation',
              ),
            ),
          ),
        ),
      );
      await tester.pump();
      expect(find.text('movie_4k.mp4'), findsOneWidget);
      expect(find.text('50%'), findsOneWidget);
      expect(find.textContaining('25.0 MB/s'), findsOneWidget);
    },
  );

  test(
    'AirClipTheme caches ThemeData reference and enables smooth Android transitions',
    () {
      final seed = AirClipTheme.accentPresets.first.color;
      final light1 = AirClipTheme.build(seed, Brightness.light);
      final light2 = AirClipTheme.build(seed, Brightness.light);
      final dark1 = AirClipTheme.build(seed, Brightness.dark);

      expect(identical(light1, light2), isTrue);
      expect(identical(light1, dark1), isFalse);
      expect(
        light1.pageTransitionsTheme.builders[TargetPlatform.android],
        isA<CupertinoPageTransitionsBuilder>(),
      );
    },
  );

  testWidgets(
    'narrow dark settings mask local identifiers and keep the theme controls usable',
    (tester) async {
      tester.view.physicalSize = const Size(340, 780);
      tester.view.devicePixelRatio = 1;
      addTearDown(tester.view.resetPhysicalSize);
      addTearDown(tester.view.resetDevicePixelRatio);
      ThemeMode? mode;
      final cfg = AirClipConfig.empty().copyWith(
        token: 'synthetic-token',
        deviceId: 'and-11223344',
        deviceName: '很长的手机名称' * 16,
        serverUrl: 'https://user:secret@example.invalid/?token=private',
        excludeFromRecents: true,
        themeMode: ThemeMode.dark,
      );
      await tester.pumpWidget(
        MaterialApp(
          theme: AirClipTheme.build(cfg.seedColor, Brightness.dark),
          home: SettingsPage(
            config: cfg,
            hasNotificationPermission: false,
            overlayAllowed: true,
            serverBufferConfig: null,
            savingServerBuffer: false,
            onSaveDeviceName: (_) async {},
            onSaveServerSettings:
                ({required serverUrl, required token}) async {},
            onSaveVpsBufferMb: (_, ttl) async {},
            onScanQr: () {},
            onPastePairingUri: () {},
            onPinShortcut: (_) {},
            onChangeThemeMode: (value) => mode = value,
            onChangeSeedColor: (_) {},
            onChoosePinnedDevice: () {},
            onToggleExcludeFromRecents: (_) {},
            onChangeLanTimeout: (_) {},
            onChangeRelayMaxThreads: (_) {},
            onRequestNotificationPermission: () {},
          ),
        ),
      );
      await tester.pumpAndSettle();
      expect(find.textContaining('最近任务隐藏'), findsOneWidget);
      expect(find.textContaining('深色模式'), findsOneWidget);
      for (final value in [cfg.token, cfg.deviceId, 'secret', 'private']) {
        expect(find.textContaining(value), findsNothing);
      }
      await tester.tap(find.text('关于'));
      await tester.pumpAndSettle();
      expect(find.textContaining(cfg.deviceId), findsNothing);
      expect(find.text('…3344'), findsOneWidget);
      await tester.tap(find.text('好的'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('通知与外观'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('浅色'));
      await tester.pumpAndSettle();
      expect(mode, ThemeMode.light);
      expect(tester.takeException(), isNull);
    },
  );

  testWidgets('Per-device routes coexist with the VPS buffer settings', (
    WidgetTester tester,
  ) async {
    var cfg = AirClipConfig.empty().copyWith(
      token: 'test-token',
      serverUrl: 'https://clip.example.com/airclip',
      deviceName: 'Xiaomi 15',
      allowLan: true,
      allowVps: false,
    );

    await tester.pumpWidget(
      StatefulBuilder(
        builder: (context, setState) {
          return MaterialApp(
            theme: AirClipTheme.build(cfg.seedColor, Brightness.light),
            home: SettingsPage(
              config: cfg,
              hasNotificationPermission: true,
              serverBufferConfig: const ServerBufferConfig(
                ok: true,
                maxOfflineMb: 120,
              ),
              savingServerBuffer: false,
              onSaveDeviceName: (_) async {},
              onSaveServerSettings:
                  ({required serverUrl, required token}) async {},
              onSaveVpsBufferMb: (_, ttl) async {},
              onScanQr: () {},
              onPastePairingUri: () {},
              onPinShortcut: (_) {},
              onChangeThemeMode: (_) {},
              onChangeSeedColor: (_) {},
              onChoosePinnedDevice: () {},
              onToggleExcludeFromRecents: (_) {},
              onChangeLanTimeout: (_) {},
              onChangeRelayMaxThreads: (_) {},
              onRequestNotificationPermission: () {},
            ),
          );
        },
      ),
    );
    await tester.pump();

    await tester.tap(find.text('网络与传输'));
    await tester.pumpAndSettle();

    expect(find.text('服务器与共享密钥'), findsOneWidget);
    expect(find.text('本机名称'), findsNothing);
    expect(find.text('VPS 离线缓冲'), findsOneWidget);
    expect(find.text('120'), findsOneWidget);

    expect(find.text('完全断开服务器'), findsOneWidget);
    expect(find.textContaining('P2P 直连'), findsOneWidget);
    expect(find.text('共享密钥 (Token)'), findsOneWidget);
    expect(
      tester.widget<TextField>(find.byType(TextField).at(1)).obscureText,
      isTrue,
    );

    // A button pop should glide back even after the old 220 ms cutoff.
    final page = find.ancestor(
      of: find.byType(BackButton),
      matching: find.byType(Scaffold),
    );
    await tester.tap(find.byType(BackButton));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 220));
    final width = tester.getSize(page).width;
    expect(tester.getTopLeft(page).dx, inExclusiveRange(0, width * 0.08));
    await tester.pumpAndSettle();
    expect(page, findsNothing);
    expect(find.text('设置'), findsOneWidget);
  });
}
