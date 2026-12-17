import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:airclip/widgets/fl_card.dart';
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
    expect(summary.directProbeMessage, '直连探测成功 · 局域网 2 台');
    expect(
      ProbeSummary.fromMap({
        'devices': [offline],
      }).directProbeMessage,
      isNull,
    );
    expect(ProbeSummary.fromMap({}).directProbeMessage, isNull);
  });

  testWidgets('Dashboard shows LAN status for the selected peer', (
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
            devices: devices,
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
            onPullClipboardFromPc: (_) {},
            onPushClipboardToPc: (_) {},
            onPinShortcutMenu: () {},
            onSelectDefaultTarget: (_) {},
            onPickMedia: (_, _) {},
            onPickFiles: (_) {},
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
    expect(find.byIcon(Icons.lan_rounded), findsOneWidget);
    expect(find.textContaining('本机前台监听'), findsOneWidget);
  });
}
