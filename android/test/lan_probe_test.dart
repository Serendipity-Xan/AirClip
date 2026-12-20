import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:airclip/widgets/fl_card.dart';
import 'package:airclip/widgets/route_panel.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const lan = {
    'device_id': 'lan',
    'name': 'Desktop',
    'lan_reachable': true,
    'best_lan_addr': '192.168.1.22:18443',
  };
  const offline = {
    'device_id': 'offline',
    'name': 'Laptop',
    'lan_reachable': false,
    'best_lan_addr': '10.8.5.70:18443',
  };

  test('Probe counts only reachable LAN peers', () {
    final summary = ProbeSummary.fromMap({
      'devices': [
        lan,
        {...lan, 'device_id': 'other'},
        offline,
      ],
    });
    expect(summary.probeMessage, '可见 3 台 · 在线 2 台');
    expect(
      ProbeSummary.fromMap({
        'devices': [offline],
      }).probeMessage,
      '可见 1 台 · 在线 0 台',
    );
    expect(ProbeSummary.fromMap({}).probeMessage, '可见 0 台 · 在线 0 台');
  });

  test('Dev21 visible peers and confirmed online peers are counted separately', () {
    final summary = ProbeSummary.fromMap({
      'vps_reachable': true,
      'devices': [
        {...lan, 'public_online': true},
        {...offline, 'online': true, 'public_online': false},
        {'device_id': 'wan', 'public_online': true},
        {'device_id': 'missing', 'online': true},
        {'device_id': 'hidden', 'visible': false, 'public_online': true},
      ],
    });
    expect(summary.probeMessage, '服务器可达 · 可见 4 台 · 在线 2 台');
  });

  testWidgets('Dev21 server time is separate from presence, policy and probe failures', (tester) async {
    final previous = RoutePanel.state.value;
    addTearDown(() => RoutePanel.state.value = previous);
    Future<void> show({bool? presence, int ms = 3176, int mask = 4,
        bool reachable = true, bool disconnected = false, bool probing = false}) async {
      RoutePanel.state.value = {
        'disconnect': disconnected,
        'rows': {'offline': {'mask': mask}},
      };
      final probe = ProbeSummary.fromMap({
        'vps_reachable': reachable,
        'vps_latency_ms': ms,
        'vps_error': reachable ? null : '服务器不可达',
        'devices': [{...offline, 'online': true, 'public_online': presence}],
      });
      await tester.pumpWidget(MaterialApp(home: Scaffold(body: DashboardPage(
        config: AirClipConfig.empty().copyWith(token: 'test', serverUrl: 'https://example.invalid'),
        devices: probe.devices,
        lastProbe: probe,
        probing: probing,
        receiverState: ReceiverState.stopped(),
        pullingClipboard: false,
        pushingClipboard: false,
        onProbe: () {},
        onPullClipboard: () {},
        onPushClipboardToPc: () {},
        onPinShortcutMenu: () {},
        onPickMedia: () {},
        onPickFiles: () {},
        onOpenPairing: () {},
      ))));
    }
    await show(presence: true);
    final status = find.widgetWithText(StatusPill, '公网在线');
    final latency = find.widgetWithText(StatusPill, '3176ms');
    expect(tester.widget<StatusPill>(status).showDot, isTrue);
    expect(tester.widget<StatusPill>(latency).showDot, isFalse);
    expect(tester.getSize(status).height, tester.getSize(latency).height);
    expect(find.byTooltip('本机向服务器注册并获取设备名单的耗时'), findsOneWidget);
    await show(presence: false);
    expect(find.text('设备离线'), findsOneWidget);
    expect(find.textContaining('可公网暂存'), findsOneWidget);
    expect(latency, findsOneWidget);
    await show(presence: false, mask: 2);
    expect(find.textContaining('可公网暂存'), findsNothing);
    await show();
    expect(find.text('状态未知'), findsOneWidget);
    for (final invalid in [() => show(ms: -1), () => show(probing: true)]) {
      await invalid();
      expect(latency, findsNothing);
    }
    await show(reachable: false, presence: true);
    expect(find.text('服务器不可达'), findsOneWidget);
    expect(latency, findsNothing);
    await show(disconnected: true, presence: true);
    expect(find.widgetWithText(StatusPill, '已断开服务器'), findsOneWidget);
    expect(latency, findsNothing);
  });

  testWidgets('Dashboard shows LAN status for the sole peer', (
    tester,
  ) async {
    final devices = [DeviceInfo.fromMap(lan), DeviceInfo.fromMap(offline)];
    Future<void> showPeer(String id) => tester.pumpWidget(
      MaterialApp(
        home: Scaffold(
          body: DashboardPage(
            config: AirClipConfig.empty().copyWith(
              token: 'test',
              defaultTargetId: id,
            ),
            devices: devices.where((peer) => peer.deviceId == id).toList(),
            lastProbe: null,
            probing: false,
            receiverState: const ReceiverState(
              running: true,
              wsConnected: false,
              lanAddr: '192.168.1.23:18443',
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
    await showPeer('offline');
    expect(find.text('仅局域网'), findsOneWidget);
    expect(find.textContaining('同一局域网'), findsOneWidget);
    await showPeer('lan');
    expect(find.widgetWithText(StatusPill, '局域网直连'), findsOneWidget);
    expect(find.textContaining('本机前台监听'), findsOneWidget);
  });
}
