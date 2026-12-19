import 'package:airclip/models/airclip_models.dart';
import 'package:airclip/pages/history_page.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  TestWidgetsFlutterBinding.ensureInitialized();
  const channel = MethodChannel('com.airclip/native');
  final messenger = TestDefaultBinaryMessengerBinding.instance.defaultBinaryMessenger;
  final requests = <Map<Object?, Object?>>[];
  final records = <TransferRecord>[];
  final batches = <Map<String, Object>>[];
  late StateSetter refresh;

  String batchId(int n) => '$n'.padLeft(64, 'a');
  TransferRecord card(int n, bool received) => TransferRecord.fromMap({
    'id': 'same-wire-id',
    'history_id': '$n'.padLeft(32, 'b'),
    'timestamp': 12345,
    'summary': 'photo-$n.png',
    'saved_uri': 'content://synthetic/$n',
    'direction': received ? 'received' : 'sent',
    'route': 'lan',
  });

  setUp(() {
    requests.clear();
    records
      ..clear()
      ..addAll([card(1, false), card(2, true)]);
    batches
      ..clear()
      ..addAll(List.generate(5, (n) => <String, Object>{
        'history_id': batchId(n),
        'key': '000000000000', // same short display number, distinct identities
        'total': 1,
        'saved': 0,
        'pending': n == 0 ? 0 : 1,
        'failed': n == 0 ? 1 : 0,
        'reason': n == 0 ? '文件校验不符' : '',
        'cancelled': false,
        'unconfirmed': false,
      }));
    messenger.setMockMethodCallHandler(channel, (call) async {
      if (call.method == 'lanReceiveSummaries') return batches;
      expect(call.method, 'removeHistory');
      final args = call.arguments as Map<Object?, Object?>;
      requests.add(args);
      final ids = args['batches'] as List;
      batches.removeWhere((row) => ids.contains(row['history_id']));
      return true;
    });
  });
  tearDown(() => messenger.setMockMethodCallHandler(channel, null));

  Future<void> open(WidgetTester tester, {bool received = true}) async {
    await tester.pumpWidget(MaterialApp(
      home: StatefulBuilder(builder: (context, setState) {
        refresh = setState;
        return HistoryPage(
          records: records.toList(),
          onRefresh: () async {},
          onRemoved: (ids) => setState(() {
            records.removeWhere((r) => ids.contains(r.historyId));
          }),
          onCopyText: (_) => fail('unexpected copy'),
          onOpenUri: (_, _, _) => fail('unexpected open'),
        );
      }),
    ));
    if (received) await tester.tap(find.text('已接收'));
    await tester.pumpAndSettle();
  }

  Future<void> reveal(WidgetTester tester, Finder target) async {
    await tester.drag(target, const Offset(-900, 0));
    await tester.pumpAndSettle();
    expect(requests, isEmpty);
    expect(find.byType(AlertDialog), findsNothing);
    expect(find.byIcon(Icons.remove_circle_outline_rounded), findsOneWidget);
  }

  for (final received in [false, true]) {
    testWidgets('Dev18 full swipe waits for tap, received=$received', (tester) async {
      await open(tester, received: received);
      final target = records.firstWhere((r) => r.isReceived == received);
      await reveal(tester, find.text(target.summary));
      await tester.tap(find.text('移除'));
      await tester.pumpAndSettle();
      expect(requests.single, {
        'received': received,
        'records': [target.historyId],
        'batches': [],
      });
      expect(find.text(target.summary), findsNothing);
      expect(find.byType(AlertDialog), findsNothing);
      expect(records.single.isReceived, !received);
      expect(batches.length, 5);
    });

    testWidgets('Dev18 clear freezes selected tab, received=$received', (tester) async {
      await open(tester, received: received);
      final target = records.firstWhere((r) => r.isReceived == received);
      await tester.tap(find.text('清空'));
      await tester.pumpAndSettle();
      expect(requests, isEmpty);
      expect(find.byType(AlertDialog), findsOneWidget);
      refresh(() => records.add(card(3, received)));
      await tester.pump();
      await tester.tap(find.text('确认清空'));
      await tester.pumpAndSettle();
      expect(requests.single, {
        'received': received,
        'records': [target.historyId],
        'batches': received ? List.generate(5, batchId) : [],
      });
      expect(records.length, 2);
      expect(find.text('photo-3.png'), findsOneWidget);
      expect(batches.length, received ? 0 : 5);
    });
  }

  testWidgets('Dev18 expanded row removes only the exact batch', (tester) async {
    await open(tester);
    await tester.tap(find.text('展开'));
    await tester.pumpAndSettle();
    await reveal(tester, find.text('失败 1 · 文件校验不符'));
    await tester.tap(find.text('移除'));
    await tester.pumpAndSettle();
    expect(requests.single['batches'], [batchId(0)]);
    expect(find.text('待核实 · 4 批'), findsOneWidget);
    expect(find.text('收起'), findsOneWidget);
    expect(find.byType(AlertDialog), findsNothing);
    expect(records.length, 2);
  });

  testWidgets('Dev18 stack only, actual count and cancel', (tester) async {
    await open(tester);
    for (final confirm in [false, true]) {
      await reveal(tester, find.text('待核实 · 5 批'));
      await tester.tap(find.text('全部移除'));
      await tester.pumpAndSettle();
      expect(find.text('移除这 5 批记录？'), findsOneWidget);
      expect(find.text('已保存的文件会保留'), findsOneWidget);
      expect(requests, isEmpty);
      await tester.tap(find.text(confirm ? '全部移除' : '取消'));
      await tester.pumpAndSettle();
    }
    expect(requests.single['batches'], List.generate(5, batchId));
    expect(requests.single['records'], isEmpty);
    expect(find.text('局域网接收记录'), findsNothing);
    expect(find.text('photo-2.png'), findsOneWidget);
    expect(records.length, 2);
  });
}
