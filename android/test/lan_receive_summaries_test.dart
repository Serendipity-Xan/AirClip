import 'dart:async';

import 'package:airclip/pages/history_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const channel = MethodChannel('com.airclip/native');
  TestWidgetsFlutterBinding.ensureInitialized();
  final messenger = TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
  final calls = <String>[];
  Map<String, Object> row(int n) => {
    'key': n.toRadixString(16).padLeft(12, '0'),
    'history_id': n.toRadixString(16).padLeft(64, '0'),
    'total': 10,
    'saved': 6,
    'pending': 1,
    'cancelled': false,
    'unconfirmed': false,
    'uri': 'content://secret',
  };
  Widget page(int revision) => MaterialApp(
    home: HistoryPage(
      revision: revision,
      records: const [],
      onRefresh: () async {},
      onRemoved: (_) {},
      onCopyText: (_) {},
      onOpenUri: (_, _, _) {},
    ),
  );
  Future<void> open(WidgetTester tester, Future<Object?> Function() read) async {
    calls.clear();
    messenger.setMockMethodCallHandler(channel, (call) async {
      calls.add(call.method);
      return read();
    });
    addTearDown(() => messenger.setMockMethodCallHandler(channel, null));
    await tester.pumpWidget(page(1));
    expect(calls, isEmpty);
    await tester.tap(find.text('已接收'));
    await tester.pumpAndSettle();
  }

  testWidgets('only local counts and distinct cancellation outcomes', (tester) async {
    await open(tester, () async => [
      row(1),
      {...row(2), 'cancelled': true},
      {...row(3), 'unconfirmed': true},
    ]);
    expect(find.text('局域网接收记录'), findsOneWidget);
    expect(find.text('待核实 · 3 批'), findsOneWidget);
    await tester.tap(find.text('展开'));
    await tester.pumpAndSettle();
    expect(find.textContaining('已保存 6 · 待核实 1 · 无记录 3'), findsNWidgets(3));
    expect(find.textContaining('已取消'), findsOneWidget);
    expect(find.textContaining('取消未确认'), findsOneWidget);
    expect(find.textContaining('发送设备'), findsNothing);
    expect(find.textContaining('secret'), findsNothing);
    expect(find.text('继续传输'), findsNothing);
    expect(find.text('暂无已接收记录'), findsNothing);
    expect(calls, ['lanReceiveSummaries']);
  });

  testWidgets('malformed or complete rows cannot impersonate a pending batch', (tester) async {
    await open(tester, () async => [
      {...row(1), 'key': 'private/path'},
      {...row(2), 'saved': 10, 'pending': 0},
      {...row(3), 'pending': 5},
      {...row(4), 'saved': -1},
      {...row(5), 'cancelled': 'true'},
      {...row(6), 'history_id': '000000000006'},
      {...row(7), 'failed': 4, 'reason': '过多'},
      {...row(8), 'failed': 1, 'reason': ''},
    ]);
    expect(find.text('局域网接收记录'), findsNothing);
    expect(find.textContaining('private'), findsNothing);
  });

  testWidgets('expands all recent batches inline without another bridge call', (tester) async {
    await open(tester, () async => List.generate(30, row));
    expect(find.text('待核实 · 20 批'), findsOneWidget);
    expect(find.textContaining('000000000000'), findsNothing);
    await tester.tap(find.text('展开'));
    await tester.pumpAndSettle();
    expect(find.textContaining('批次 '), findsNWidgets(20));
    expect(find.byTooltip('下一页'), findsNothing);
    await tester.tap(find.text('收起'));
    await tester.pumpAndSettle();
    expect(find.textContaining('000000000000'), findsNothing);
    expect(calls, ['lanReceiveSummaries']);
  });

  testWidgets('discard stale results when the device group changes', (tester) async {
    final old = Completer<Object?>();
    await open(tester, () => calls.length == 1 ? old.future : Future.value([row(2)]));
    await tester.pumpWidget(page(2));
    await tester.pumpAndSettle();
    old.complete([row(1)]);
    await tester.pumpAndSettle();
    await tester.tap(find.text('展开'));
    await tester.pumpAndSettle();
    expect(find.textContaining('000000000001'), findsNothing);
    expect(find.textContaining('000000000002'), findsOneWidget);
  });
}
