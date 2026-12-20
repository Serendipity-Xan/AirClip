import 'package:airclip/main.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('foreground sync does not add probes or pull content', (
    tester,
  ) async {
    const native = MethodChannel('com.airclip/native');
    const events = MethodChannel('com.airclip/events');
    const config = {'device_id': 'phone', 'token': 'synthetic'};
    final messenger = tester.binding.defaultBinaryMessenger;
    final calls = <String>[];
    const devices = [
      {'device_id': 'peer', 'online': true, 'lan_reachable': true},
    ];
    messenger.setMockMethodCallHandler(events, (_) async => null);
    messenger.setMockMethodCallHandler(native, (call) async {
      calls.add(call.method);
      switch (call.method) {
        case 'getBootstrapState':
          return {'config': config, 'devices': devices};
        case 'probeAndRefreshDevices':
          return {'devices': devices};
        case 'getConfig':
          return config;
        case 'getCachedDevices':
          return devices;
        case 'routes':
          return {'ok': true};
        default:
          return null;
      }
    });
    addTearDown(() {
      messenger.setMockMethodCallHandler(native, null);
      messenger.setMockMethodCallHandler(events, null);
    });
    await tester.pumpWidget(const AirClipApp());
    await tester.pumpAndSettle();
    final dashboard = find.byType(DashboardPage);
    expect(
      tester.widget<DashboardPage>(dashboard).devices.single.lanReachable,
      isTrue,
    );
    expect(tester.widget<DashboardPage>(dashboard).lastProbe, isNotNull);
    calls.clear();
    await tester.pump(const Duration(seconds: 66));
    expect(tester.widget<DashboardPage>(dashboard).lastProbe, isNull);
    expect(calls.where((c) => c == 'routes'), hasLength(11));
    expect(calls.toSet(), {'routes', 'transferTasks'});
    await messenger.handlePlatformMessage(
      events.name,
      const StandardMethodCodec().encodeSuccessEnvelope({
        'type': 'history_updated',
      }),
      null,
    );
    await tester.pumpAndSettle();
    expect(calls, contains('getCachedDevices'));
    expect(
      tester.widget<DashboardPage>(dashboard).devices.single.lanReachable,
      isTrue,
    );
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
    calls.clear();
    await tester.pump(const Duration(seconds: 66));
    expect(calls, isEmpty);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.pumpAndSettle();
    calls.clear();
    await tester.pump(const Duration(seconds: 12));
    expect(calls.where((c) => c == 'routes'), hasLength(2));
    expect(calls.toSet(), {'routes', 'transferTasks'});
    await tester.pumpWidget(const SizedBox.shrink());
  });
}
