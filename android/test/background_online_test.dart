import 'dart:async';

import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/settings_page.dart';
import 'package:airclip/widgets/background_online_card.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

const off = {'enabled': false, 'active': false, 'message': ''};
const paused = {'enabled': true, 'active': false, 'message': ''};
const running = {'enabled': true, 'active': true, 'message': ''};

void main() {
  const channel = MethodChannel('com.airclip/native');
  final toggle = find.descendant(
    of: find.byType(BackgroundOnlineCard),
    matching: find.byType(Switch),
  );
  final refresh = find.byTooltip('刷新后台服务状态');
  final calls = <MethodCall>[];
  late Future<Object?> Function(MethodCall) reply;

  setUp(() {
    calls.clear();
    TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(channel, (call) {
          calls.add(call);
          return reply(call);
        });
  });

  Future<void> openCard(WidgetTester tester) async {
    await tester.pumpWidget(
      const MaterialApp(home: Scaffold(body: BackgroundOnlineCard())),
    );
    await tester.pumpAndSettle();
  }

  testWidgets(
    'only queries on opening General; switch echoes native preference, not service activity',
    (tester) async {
      reply = (call) async =>
          call.method == 'setBackgroundOnline' &&
              call.arguments['enabled'] == true
          ? paused
          : off;
      await tester.pumpWidget(
        MaterialApp(
          home: SettingsPage(
            config: AirClipConfig.empty(),
            hasNotificationPermission: false,
            serverBufferConfig: null,
            savingServerBuffer: false,
            onSaveServerSettings:
                ({
                  required serverUrl,
                  required token,
                  required deviceName,
                  required manualLanAddr,
                }) async {},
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
            onRequestNotificationPermission: () =>
                fail('must not prompt automatically'),
          ),
        ),
      );
      expect(calls, isEmpty);
      await tester.tap(find.text('通用与权限'));
      await tester.pumpAndSettle();
      expect(calls.single.method, 'getBackgroundOnline');
      expect(calls.single.arguments, isNull);
      expect(find.text('后台保持在线'), findsOneWidget);
      expect(find.textContaining('常驻通知'), findsOneWidget);
      expect(find.textContaining('额外耗电'), findsOneWidget);
      expect(find.textContaining('划掉会暂时下线'), findsOneWidget);
      expect(tester.widget<Switch>(toggle).value, isFalse);
      await tester.tap(toggle);
      await tester.pumpAndSettle();
      expect(calls.last.method, 'setBackgroundOnline');
      expect(calls.last.arguments, {'enabled': true});
      expect(tester.widget<Switch>(toggle).value, isTrue);
      expect(find.text('已开启 · 常驻服务未运行'), findsOneWidget);
      await tester.tap(toggle);
      await tester.pumpAndSettle();
      expect(calls.last.arguments, {'enabled': false});
      expect(find.text('已关闭 · 常驻服务未运行'), findsOneWidget);
      expect(calls, hasLength(3));
    },
  );

  testWidgets('refresh and resume re-read service without restarting it', (
    tester,
  ) async {
    var state = paused;
    reply = (_) async => state;
    await openCard(tester);
    expect(tester.widget<Switch>(toggle).value, isTrue);
    state = running;
    await tester.tap(refresh);
    await tester.pumpAndSettle();
    expect(find.text('已开启 · 常驻服务运行中'), findsOneWidget);
    final transition = tester.binding.handleAppLifecycleStateChanged;
    transition(AppLifecycleState.inactive);
    transition(AppLifecycleState.hidden);
    transition(AppLifecycleState.paused);
    state = paused;
    transition(AppLifecycleState.hidden);
    transition(AppLifecycleState.inactive);
    transition(AppLifecycleState.resumed);
    await tester.pumpAndSettle();
    expect(find.text('已开启 · 常驻服务未运行'), findsOneWidget);
    expect(calls, hasLength(3));
    expect(calls.map((c) => c.method), everyElement('getBackgroundOnline'));
  });

  testWidgets(
    'handles missing method and invalid responses without guessing success',
    (tester) async {
      reply = (_) async => throw MissingPluginException();
      await openCard(tester);
      expect(find.textContaining('当前版本不支持'), findsOneWidget);
      expect(tester.widget<Switch>(toggle).onChanged, isNull);
      reply = (_) async => {'enabled': true};
      await tester.tap(refresh);
      await tester.pumpAndSettle();
      expect(find.text('状态未知'), findsOneWidget);
      expect(tester.widget<Switch>(toggle).onChanged, isNull);
      reply = (_) async => off;
      await tester.tap(refresh);
      await tester.pumpAndSettle();
      expect(tester.widget<Switch>(toggle).onChanged, isNotNull);
    },
  );

  testWidgets('does not toggle optimistically or hide a permission error', (
    tester,
  ) async {
    final pending = Completer<Object?>();
    reply = (call) => call.method == 'getBackgroundOnline'
        ? Future<Object?>.value(off)
        : pending.future;
    await openCard(tester);
    await tester.tap(toggle);
    await tester.pumpAndSettle();
    expect(calls.last.method, 'setBackgroundOnline');
    expect(find.text('正在更新…'), findsOneWidget);
    expect(tester.widget<Switch>(toggle).onChanged, isNull);
    expect(tester.widget<Switch>(toggle).value, isFalse);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    pending.complete({...off, 'message': '请先授予通知权限'});
    await tester.pumpAndSettle();
    expect(find.text('请先授予通知权限'), findsOneWidget);
    expect(tester.widget<Switch>(toggle).value, isFalse);
    reply = (_) async =>
        throw PlatformException(code: 'denied', message: '系统拒绝启动服务');
    await tester.tap(toggle);
    await tester.pumpAndSettle();
    expect(find.text('系统拒绝启动服务'), findsOneWidget);
    expect(find.text('状态未知'), findsOneWidget);
    expect(tester.widget<Switch>(toggle).onChanged, isNull);
    expect(tester.widget<Switch>(toggle).value, isFalse);
  });
}
