import 'dart:async';

import 'package:airclip/main.dart';
import 'package:airclip/widgets/lan_outbox_panel.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const native = MethodChannel('com.airclip/native');
  const events = MethodChannel('com.airclip/events');
  const config = {'device_id': 'phone', 'token': 'synthetic'};
  const id = 'b_0123456789abcdef0123456789abcdef';
  const title = '电脑 A · 共 10 项';
  final batch = {
    'id': id,
    'title': title,
    'items': [
      for (var i = 1; i <= 6; i++) '$i 已送达',
      '7 待确认',
      for (var i = 8; i <= 10; i++) '$i 未发送',
    ],
    'canResume': true,
  };
  late List<MethodCall> calls;
  late Object? Function() cards;
  late Future<String> Function() action;
  Iterable<dynamic> actions() =>
      calls.where((c) => c.method == 'lanOutboxAction').map((c) => c.arguments);

  Future<void> open(WidgetTester tester) async {
    calls = [];
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(events, (_) async => null);
    messenger.setMockMethodCallHandler(native, (call) async {
      calls.add(call);
      switch (call.method) {
        case 'getBootstrapState':
          return {'config': config};
        case 'getConfig':
          return config;
        case 'routes':
          return {'ok': true};
        case 'probeAndRefreshDevices':
          return {};
        case 'lanOutboxCards':
          return cards();
        case 'lanOutboxAction':
          return await action();
        default:
          return null;
      }
    });
    tester.view.physicalSize = const Size(380, 1200);
    tester.view.devicePixelRatio = 1;
    addTearDown(() {
      messenger.setMockMethodCallHandler(native, null);
      messenger.setMockMethodCallHandler(events, null);
      tester.view.resetPhysicalSize();
      tester.view.resetDevicePixelRatio();
    });
    await tester.pumpWidget(const AirClipApp());
    await tester.pumpAndSettle();
  }

  setUp(() {
    cards = () => [batch];
    action = () async => '已核对';
  });

  testWidgets(
    'home lists 6/1/3 outcomes; checking never resumes or selects a target',
    (tester) async {
      await open(tester);
      expect(find.text(title), findsOneWidget);
      for (final label in batch['items'] as List<String>) {
        expect(find.text(label), findsOneWidget);
      }
      expect(actions(), isEmpty);
      calls.clear();
      await tester.tap(find.text('只核对'));
      await tester.pumpAndSettle();
      expect(actions(), [
        {'id': id, 'action': 'check'},
      ]);
      expect(
        calls.map((c) => c.method).where((name) => name != 'transferTasks'),
        ['lanOutboxAction', 'lanOutboxCards'],
      );
      expect(find.text('7 待确认'), findsOneWidget);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets('only a confirmed checkpoint offers partial continuation', (
    tester,
  ) async {
    cards = () => [
      {
        ...batch,
        'items': ['视频 · 已接收 80%'],
        'hasPartial': true,
      },
    ];
    await open(tester);
    expect(find.text('只继续未发项'), findsNothing);
    expect(actions(), isEmpty);
    await tester.tap(find.text('继续传输'));
    await tester.pumpAndSettle();
    expect(actions(), [
      {'id': id, 'action': 'resumePartial'},
    ]);
    await tester.pumpWidget(const SizedBox.shrink());
  });

  testWidgets(
    'resume is single flight; refreshed unknown item cannot be retried',
    (tester) async {
      final pending = Completer<String>();
      action = () => pending.future;
      await open(tester);
      final button = find.text('只继续未发项');
      await tester.tap(button);
      await tester.tap(button);
      await tester.pump();
      await tester.tap(find.text('只核对'));
      expect(actions(), [
        {'id': id, 'action': 'resume'},
      ]);
      cards = () => [
        {
          ...batch,
          'canResume': false,
          'items': ['7 待确认'],
        },
      ];
      pending.complete('已继续未发项');
      await tester.pumpAndSettle();
      expect(button, findsNothing);
      expect(find.text('7 待确认'), findsOneWidget);
      expect(find.text('只核对'), findsOneWidget);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets(
    'remove requires explicit confirmation; stale read cannot revive record',
    (tester) async {
      await open(tester);
      await tester.tap(find.text('移除记录'));
      await tester.pumpAndSettle();
      await tester.tap(find.text('取消'));
      await tester.pumpAndSettle();
      expect(actions(), isEmpty);
      final oldRead = Completer<Object>();
      cards = () => oldRead.future;
      final panel = tester.state<LanOutboxPanelState>(
        find.byType(LanOutboxPanel),
      );
      unawaited(panel.refresh());
      await tester.pump();
      await tester.tap(find.text('移除记录'));
      await tester.pumpAndSettle();
      cards = () => [];
      action = () async => '已移除';
      await tester.tap(find.text('确认移除'));
      await tester.pumpAndSettle();
      oldRead.complete([batch]);
      await tester.pumpAndSettle();
      expect(actions(), [
        {'id': id, 'action': 'remove'},
      ]);
      expect(find.text(title), findsNothing);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );

  testWidgets(
    'old host stays usable; foreground only refreshes local results',
    (tester) async {
      cards = () => throw MissingPluginException();
      await open(tester);
      expect(find.text('中断的局域网发送'), findsNothing);
      expect(find.text('任意文件'), findsOneWidget);
      cards = () => [
        {...batch, 'canResume': 'true'},
      ];
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.paused);
      tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
      await tester.pumpAndSettle();
      expect(find.text('7 待确认'), findsOneWidget);
      expect(find.text('只继续未发项'), findsNothing);
      expect(actions(), isEmpty);
      await tester.pumpWidget(const SizedBox.shrink());
    },
  );
}
