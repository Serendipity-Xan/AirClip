import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const lan = {
    'device_id': 'lan',
    'name': 'Desktop',
    'lan_reachable': true,
    'best_lan_addr': '192.168.1.22:18443',
  };
  const usb = {
    'device_id': 'usb',
    'name': 'Laptop',
    'lan_reachable': true,
    'best_lan_addr': '10.8.5.70:18443',
    'usb_reachable': true,
  };
  final stale = {...usb, 'device_id': 'old', 'lan_reachable': false};

  test('Probe counts each reachable peer once and ignores stale USB flags', () {
    final summary = ProbeSummary.fromMap({
      'devices': [usb, lan, stale],
    });
    expect(summary.directProbeMessage, '直连探测成功 · USB 有线 1 台 · 局域网 1 台');
    expect(summary.devices.last.usbReachable, isFalse);
    final missing = DeviceInfo.fromMap({...usb, 'best_lan_addr': ''});
    expect(missing.usbReachable, isFalse);
    expect(ProbeSummary.fromMap({}).directProbeMessage, isNull);
  });

  testWidgets('Dashboard shows the selected peer’s last successful probe', (
    tester,
  ) async {
    final devices = [DeviceInfo.fromMap(lan), DeviceInfo.fromMap(usb)];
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
    await showPeer('usb');
    expect(find.text('USB 有线可用'), findsOneWidget);
    expect(find.textContaining('USB 网络共享'), findsOneWidget);
    expect(find.byIcon(Icons.usb_rounded), findsOneWidget);
    expect(find.textContaining('同 Wi-Fi'), findsNothing);
    await showPeer('lan');
    expect(find.text('USB 有线可用'), findsNothing);
    expect(find.textContaining('本机前台监听'), findsOneWidget);
  });
}
