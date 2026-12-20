import 'dart:async';

import 'package:airclip/main.dart';
import 'package:airclip/pages/dashboard_page.dart';
import 'package:airclip/pages/media_picker_page.dart';
import 'package:airclip/services/native_bridge.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  const a = {'device_id': 'a', 'name': '电脑 A'};
  const b = {'device_id': 'b', 'name': '电脑 B'};
  const phone = {
    'device_id': 'phone-2',
    'name': '手机 B',
    'platform': 'android',
    'clipboard_pull_supported': true,
  };
  const mac = {'device_id': 'mac', 'name': 'Mac', 'platform': 'macos'};
  const oldMac = {...mac, 'clipboard_pull_supported': false};
  const native = MethodChannel('com.airclip/native');
  const events = MethodChannel('com.airclip/events');
  late List<MethodCall> calls;

  Future<void> openHome(
    WidgetTester tester, {
    List<Map<String, Object>> devices = const [a, b],
    String defaultId = '',
    bool needsSelection = false,
    bool cancelDocuments = false,
    bool loseDispatchReply = false,
    bool Function()? overlayPermission,
    bool Function()? notificationPermission,
    bool? shortcutSupported = true,
    String Function(MethodCall)? shortcutRequest,
    Map<String, String>? Function()? shortcutCheck,
    VoidCallback? onClipboardRead,
    bool openSettings = true,
    Map<String, Object> Function(MethodCall)? pullResult,
    Completer<Map<String, String>>? clipboard,
  }) async {
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    calls = [];
    final config = {
      'device_id': 'phone',
      'token': 'test-only',
      'default_target_id': defaultId,
      'needs_target_selection': needsSelection,
      'ask_when_multiple': false,
    };
    final messenger = tester.binding.defaultBinaryMessenger;
    messenger.setMockMethodCallHandler(events, (_) async => null);
    messenger.setMockMethodCallHandler(SystemChannels.platform, (call) async {
      if (call.method == 'Clipboard.getData') {
        onClipboardRead?.call();
        return clipboard?.future ?? {'text': 'synthetic'};
      }
      return null;
    });
    messenger.setMockMethodCallHandler(native, (call) async {
      calls.add(call);
      switch (call.method) {
        case 'pickDocuments':
          return cancelDocuments
              ? {'cancelled': true}
              : {'ok': true, 'uris': ['content://test/one', 'content://test/two']};
        case 'sendUris':
          if (loseDispatchReply) throw PlatformException(code: 'lost');
          return {'ok': true};
        case 'pullClipboardFromPc':
          return pullResult?.call(call);
        case 'canDrawOverlays':
          return overlayPermission?.call() ?? false;
        case 'openOverlaySettings':
          return openSettings;
        case 'hasNotificationPermission':
          return notificationPermission?.call() ?? true;
        case 'getBackgroundOnline':
          return {'enabled': false, 'active': false, 'message': ''};
        case 'isPinShortcutSupported':
          return shortcutSupported;
        case 'checkClipboardShortcut':
          return shortcutCheck?.call();
        case 'openShortcutSettings':
          return openSettings;
        case 'pinClipboardShortcut':
          return {
            'state': shortcutRequest?.call(call) ?? 'requested',
            'mode': call.arguments['mode'],
            'label': call.arguments['mode'] == 'pull' ? '拉取剪贴板' : '发手机剪贴板',
          };
        case 'getBootstrapState':
          return {'config': config, 'devices': devices,
            'has_notification_permission': notificationPermission?.call() ?? true};
        case 'probeAndRefreshDevices':
          return {'devices': devices};
        case 'getCachedDevices':
          return devices;
        case 'saveConfig':
          config.addAll((call.arguments as Map).cast<String, Object>());
          config['needs_target_selection'] = false;
          return config;
        case 'getConfig':
          return config;
        default:
          return null;
      }
    });
    addTearDown(() {
      messenger.setMockMethodCallHandler(native, null);
      messenger.setMockMethodCallHandler(events, null);
      messenger.setMockMethodCallHandler(SystemChannels.platform, null);
      tester.view.resetPhysicalSize();
      tester.view.resetDevicePixelRatio();
    });
    tester.view.physicalSize = const Size(440, 1050);
    tester.view.devicePixelRatio = 1;
    await tester.pumpWidget(const AirClipApp());
    await tester.pumpAndSettle();
  }

  Finder row(String id) => find.byKey(ValueKey('target:$id'));

  Future<void> tap(WidgetTester tester, String label) async {
    await tester.tap(find.text(label));
    await tester.pumpAndSettle();
  }

  String? targetOf(String method) => calls
      .singleWhere((call) => call.method == method)
      .arguments['target_device_id'];

  for (final action in {
    '任意文件': 'sendUris',
    '拉取剪贴板': 'pullClipboardFromPc',
    '发手机剪贴板': 'pushClipboardToPc',
  }.entries) {
    testWidgets('${action.key} must ask every time, even with one online and a pin', (tester) async {
      await openHome(tester, devices: [{...a, 'online': true}, b], defaultId: 'b');
      await tap(tester, action.key);
      expect(tester.getTopLeft(row('b')).dy, lessThan(tester.getTopLeft(row('a')).dy));
      await tap(tester, '取消');
      expect(calls.any((c) => c.method == action.value), isFalse);
      await tap(tester, action.key);
      await tap(tester, '电脑 A');
      expect(targetOf(action.value), 'a');
      await tap(tester, action.key);
      expect(row('b'), findsOneWidget);
      await tap(tester, '取消');
      expect(calls.any((call) => call.method == 'saveConfig'), isFalse);
    });
  }

  testWidgets('pull requires an explicit nonblank source before dispatch', (tester) async {
    await openHome(tester);
    for (final id in ['', ' ', ' a', 'a ']) {
      await expectLater(
        NativeBridge.pullClipboard(targetDeviceId: id),
        throwsArgumentError,
      );
    }
    expect(calls.where((c) => c.method == 'pullClipboardFromPc'), isEmpty);
  });

  testWidgets('unsupported pinned source stays visible for other actions', (tester) async {
    await openHome(
      tester,
      devices: [oldMac, {...phone, 'online': true}],
      defaultId: 'mac',
      pullResult: (_) => {'ok': true, 'kind': 'file', 'message': '文件已保存到下载'},
    );
    await tap(tester, '拉取剪贴板');
    expect(find.text('选择剪贴板来源'), findsOneWidget);
    expect(find.text('当前版本不支持拉取'), findsOneWidget);
    expect(tester.widget<ListTile>(row('mac')).enabled, isFalse);
    expect(tester.widget<ListTile>(row('mac')).onTap, isNull);
    expect(calls.where((c) => c.method == 'pullClipboardFromPc'), isEmpty);
    await tap(tester, '手机 B');
    expect(targetOf('pullClipboardFromPc'), 'phone-2');
    expect(find.text('文件已保存到下载'), findsOneWidget);
    await tap(tester, '任意文件');
    expect(tester.widget<ListTile>(row('mac')).enabled, isTrue);
    expect(find.text('当前版本不支持拉取'), findsNothing);
    await tap(tester, 'Mac');
    expect(targetOf('sendUris'), 'mac');
  });

  testWidgets('a sole unsupported device cannot bypass source checks', (tester) async {
    await openHome(tester, devices: [oldMac]);
    await tap(tester, '拉取剪贴板');
    expect(row('mac'), findsNothing);
    expect(find.text('当前版本不支持拉取'), findsOneWidget);
    await tester.pump(const Duration(milliseconds: 1600));
    await tester.tap(find.byTooltip('临时选择拉取来源'));
    await tester.pumpAndSettle();
    expect(find.text('当前版本不支持拉取'), findsOneWidget);
    expect(find.textContaining('原置顶设备已移除'), findsNothing);
    expect(tester.widget<ListTile>(row('mac')).enabled, isFalse);
    await tap(tester, '取消');
    expect(calls.where((c) => c.method == 'pullClipboardFromPc'), isEmpty);
  });

  testWidgets('unknown support, offline and failed probes do not disable pull', (tester) async {
    await openHome(tester, devices: [
      {...mac, 'online': true},
      {...a, 'lan_probe_failed': true, 'clipboard_pull_supported': 'false'},
      {...phone, 'online': false},
    ]);
    await tap(tester, '拉取剪贴板');
    expect(find.text('拉取能力未知'), findsNWidgets(2));
    expect(find.textContaining('局域网探测失败'), findsOneWidget);
    expect(find.textContaining('Android · 离线'), findsOneWidget);
    expect(find.text('当前版本不支持拉取'), findsNothing);
    for (final id in ['mac', 'a', 'phone-2']) {
      expect(tester.widget<ListTile>(row(id)).enabled, isTrue);
    }
    await tap(tester, 'Mac');
    expect(targetOf('pullClipboardFromPc'), 'mac');
  });

  for (final action in ['cancel', 'dismiss', 'approve', 'support changed', 'error']) {
    testWidgets('online pull stays bound to the selected source on $action', (tester) async {
      final devices = <Map<String, Object>>[a, {
        ...b, 'platform': 'windows', 'online': true, 'epoch': 4, 'revision': 7, 'lan_cert_fp': 'fp-b',
      }];
      await openHome(
        tester,
        devices: devices,
        defaultId: 'a',
        pullResult: (call) {
          if (call.arguments['allow_wan'] != true) {
            return {'ok': false, 'kind': 'wan_choice'};
          }
          if (action == 'error') throw PlatformException(code: 'test');
          return {'ok': true, 'kind': 'text', 'message': '已复制'};
        },
      );
      final home = tester.widget<DashboardPage>(find.byType(DashboardPage));
      await tap(tester, '拉取剪贴板');
      await tester.tap(row('b'));
      // The dashboard progress indicator animates while the dialog is open.
      await tester.pump();
      await tester.pump(const Duration(milliseconds: 400));
      await tester.pump(const Duration(milliseconds: 300));
      expect(find.textContaining('「电脑 B」'), findsOneWidget);
      expect(find.textContaining('ID：b'), findsOneWidget);
      final pulls = calls.where((c) => c.method == 'pullClipboardFromPc');
      const binding = {'target_device_id': 'b', 'epoch': 4, 'revision': 7, 'lan_cert_fp': 'fp-b'};
      expect(pulls.single.arguments, binding);
      if (action == 'support changed') {
        devices[1] = {...devices[1], 'clipboard_pull_supported': false};
        home.onProbe();
        await tester.pump();
        await tester.pump();
      }
      if (action == 'dismiss') {
        await tester.tapAt(const Offset(10, 10));
        await tester.pumpAndSettle();
      } else {
        await tap(tester, action == 'cancel' ? '取消' : '通过公网获取');
      }
      final cancellations = calls.where((c) => c.method == 'cancelClipboardPull');
      expect(cancellations.length, action == 'approve' ? 0 : 1);
      if (cancellations.isNotEmpty) expect(cancellations.single.arguments, isNull);
      final submitted = action == 'approve' || action == 'error';
      expect(pulls.length, submitted ? 2 : 1);
      if (submitted) {
        expect(pulls.last.arguments, {
          ...binding,
          'allow_wan': true,
        });
      }
      expect(calls.where((c) => c.method == 'saveConfig'), isEmpty);
    });
  }

  for (final system in [false, true]) {
    testWidgets('Dev20 media first, choose target after selection (system=$system)', (
      tester,
    ) async {
      final devices = <Map<String, Object>>[a, b];
      await openHome(tester, devices: devices);
      final home = tester.widget<DashboardPage>(find.byType(DashboardPage));
      await tester.tap(find.text('图片 / 视频'));
      await tester.pumpAndSettle();
      expect(row('a'), findsNothing);
      devices[1] = {...b, 'lan_reachable': true};
      home.onProbe();
      await tester.pumpAndSettle();
      final picker = find.byType(MediaPickerPage);
      final name = tester.widget<MediaPickerPage>(picker).targetName;
      if (system) {
        await tester.tap(find.byTooltip('使用系统选择器'));
      } else {
        Navigator.of(tester.element(picker)).pop(['content://test/image']);
      }
      await tester.pumpAndSettle();
      expect(name, isNull);
      expect(calls.where((c) => c.method == 'sendUris'), isEmpty);
      await tap(tester, '电脑 A');
      expect(targetOf('sendUris'), 'a');
      final sent = calls.singleWhere((c) => c.method == 'sendUris');
      expect(sent.arguments['uris'], system
          ? ['content://test/one', 'content://test/two']
          : ['content://test/image']);
      expect(calls.any((c) => c.method == 'saveConfig'), isFalse);
    });
  }

  testWidgets('a new LAN peer during clipboard read only affects later taps', (
    tester,
  ) async {
    final clipboard = Completer<Map<String, String>>();
    final devices = <Map<String, Object>>[{...a, 'online': true}, b];
    await openHome(tester, devices: devices, clipboard: clipboard);
    await tap(tester, '发手机剪贴板');
    await tester.tap(row('a'));
    await tester.pump();
    devices[1] = {...b, 'lan_reachable': true};
    tester.widget<DashboardPage>(find.byType(DashboardPage)).onProbe();
    await tester.pump();
    await tester.pump();
    clipboard.complete({'text': 'synthetic'});
    await tester.pumpAndSettle();
    expect(targetOf('pushClipboardToPc'), 'a');
    await tester.tap(find.text('任意文件'));
    await tester.pumpAndSettle();
    await tap(tester, '电脑 B');
    expect(targetOf('sendUris'), 'b');
  });

  testWidgets('removed pin requires one explicit confirmation', (
    tester,
  ) async {
    await openHome(tester, devices: [{...b, 'online': true}], needsSelection: true);
    expect(find.text('待确认'), findsOneWidget);
    for (final label in ['任意文件', '图片 / 视频', '发手机剪贴板']) {
      await tap(tester, label);
      if (label == '图片 / 视频') {
        await tester.tap(find.byTooltip('使用系统选择器'));
        await tester.pumpAndSettle();
      }
      expect(row('b'), findsOneWidget);
      await tap(tester, '取消');
    }
    expect(find.byType(MediaPickerPage), findsNothing);
    expect(calls.where((call) => const {
      'saveConfig', 'sendUris', 'pullClipboardFromPc', 'pushClipboardToPc',
    }.contains(call.method)), isEmpty);
    await tap(tester, '拉取剪贴板');
    expect(targetOf('pullClipboardFromPc'), 'b');
    expect(find.text('待确认'), findsOneWidget);
    await tap(tester, '任意文件');
    await tester.tap(row('b'));
    await tester.pumpAndSettle();
    expect(targetOf('sendUris'), 'b');
    expect(find.text('待确认'), findsNothing);
    expect(calls.any((c) => c.method == 'saveConfig'), isFalse);
  });

  testWidgets('same-name rows stay fixed across refresh and removal aborts', (tester) async {
    final devices = <Map<String, Object>>[a, {...b, 'name': '电脑 A'}];
    await openHome(tester, devices: devices);
    final home = tester.widget<DashboardPage>(find.byType(DashboardPage));
    await tap(tester, '任意文件');
    expect(find.text('电脑 A'), findsNWidgets(2));
    final pos = tester.getCenter(row('a'));
    devices.removeAt(0);
    home.onProbe();
    await tester.pumpAndSettle();
    expect(tester.getCenter(row('a')), pos);
    await tester.tapAt(pos);
    await tester.pumpAndSettle();
    expect(calls.any((c) => c.method == 'sendUris'), isFalse);
  });

  testWidgets('Dev20 backgrounding before a choice prevents sending on resume', (tester) async {
    await openHome(tester);
    await tap(tester, '任意文件');
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    await tap(tester, '电脑 B');
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.pumpAndSettle();
    expect(calls.where((c) => c.method == 'sendUris'), isEmpty);
    expect(find.text('已选 2 项'), findsOneWidget);
    await tester.tap(find.byTooltip('清除选择'));
    await tester.pumpAndSettle();
    expect(find.text('已选 2 项'), findsNothing);
  });

  testWidgets('Dev20 cancelled document picker never opens a target or sends', (tester) async {
    await openHome(tester, cancelDocuments: true);
    await tap(tester, '任意文件');
    expect(calls.where((c) => c.method == 'pickDocuments'), hasLength(1));
    expect(row('a'), findsNothing);
    expect(calls.where((c) => c.method == 'sendUris'), isEmpty);
  });

  testWidgets('Dev20 no devices retains the batch until explicit continuation', (tester) async {
    final devices = <Map<String, Object>>[];
    await openHome(tester, devices: devices);
    await tap(tester, '任意文件');
    expect(find.text('已选 2 项'), findsOneWidget);
    expect(find.text('添加设备'), findsWidgets);
    devices.add(b);
    tester.widget<DashboardPage>(find.byType(DashboardPage)).onProbe();
    await tester.pumpAndSettle();
    expect(calls.where((c) => c.method == 'sendUris'), isEmpty);
    await tap(tester, '继续发送');
    expect(targetOf('sendUris'), 'b');
    expect(find.text('已选 2 项'), findsNothing);
    expect(calls.where((c) => c.method == 'pickDocuments'), hasLength(1));
  });

  testWidgets('Dev20 double tap and lost dispatch reply never replay a selection', (tester) async {
    await openHome(tester, devices: [b], loseDispatchReply: true);
    final dashboard = tester.widget<DashboardPage>(find.byType(DashboardPage));
    dashboard.onPickFiles();
    dashboard.onPickFiles();
    await tester.pumpAndSettle();
    expect(find.text('提交结果未知，请核对传输记录'), findsOneWidget);
    expect(find.text('继续发送'), findsNothing);
    dashboard.onProbe();
    await tester.pumpAndSettle();
    expect(calls.where((c) => c.method == 'pickDocuments'), hasLength(1));
    expect(targetOf('sendUris'), 'b');
  });

  testWidgets('Dev20 all offline still chooses before checking only the target', (tester) async {
    await openHome(tester, defaultId: 'a');
    await tap(tester, '任意文件');
    final pick = calls.singleWhere((c) => c.method == 'pickDocuments');
    expect(pick.arguments, {'media': false});
    expect(calls.where((c) => c.method == 'checkSendTargets'), isEmpty);
    expect(calls.where((c) => c.method == 'sendUris'), isEmpty);
    await tap(tester, '电脑 B');
    expect(targetOf('sendUris'), 'b');
    expect(calls.singleWhere((c) => c.method == 'sendUris').arguments['uris'],
        ['content://test/one', 'content://test/two']);
  });

  testWidgets('sole peer is direct after self and duplicate filtering', (tester) async {
    await openHome(tester, devices: [b, b, {'device_id': 'phone'}]);
    await tap(tester, '拉取剪贴板');
    expect(targetOf('pullClipboardFromPc'), 'b');
  });

  testWidgets('only settings can pin and unpin a device', (tester) async {
    await openHome(tester);
    await tap(tester, '设置');
    expect(find.text('置顶设备'), findsNothing);
    await tap(tester, '本机与设备');
    await tap(tester, '置顶设备');
    await tap(tester, '电脑 B');
    await tap(tester, '置顶设备');
    await tap(tester, '取消置顶');
    expect(calls.where((c) => c.method == 'saveConfig').map((c) => c.arguments), [
      {'default_target_id': 'b'},
      {'default_target_id': ''},
    ]);
  });

  testWidgets('settings refresh platform permissions when the app resumes', (tester) async {
    var allowed = false;
    await openHome(tester, overlayPermission: () => allowed, notificationPermission: () => allowed);
    await tap(tester, '设置');
    await tap(tester, '系统与权限');
    expect(find.textContaining('跨应用弹窗未授权'), findsOneWidget);
    await tap(tester, '显示在其他应用上层');
    expect(calls.where((c) => c.method == 'openOverlaySettings'), hasLength(1));
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    allowed = true;
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.pumpAndSettle();
    expect(find.textContaining('跨应用弹窗已授权'), findsOneWidget);
    await tester.sendKeyEvent(LogicalKeyboardKey.escape);
    await tester.pumpAndSettle();
    // The settings tab and its app bar both read 设置. Verify the route itself.
    expect(find.widgetWithText(AppBar, '设置'), findsOneWidget);
    expect(find.text('显示在其他应用上层'), findsNothing);
    expect(find.textContaining('通知已开启'), findsOneWidget);
    await tap(tester, '通知与外观');
    expect(find.text('通知权限已开启'), findsOneWidget);
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
    allowed = false;
    tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
    await tester.pumpAndSettle();
    expect(find.text('未授予通知权限'), findsOneWidget);
    expect(calls.where((c) => c.method == 'requestNotificationPermission'), isEmpty);
    await tester.pageBack();
    await tester.pumpAndSettle();
    await tap(tester, '剪贴板');
    expect(find.textContaining('跨应用弹窗未授权'), findsOneWidget);
    expect(find.textContaining('20 秒'), findsOneWidget);
    expect(find.textContaining('6 秒'), findsOneWidget);
    expect(find.text('添加'), findsNWidgets(2));
    await tester.tap(find.text('添加').first);
    await tester.pumpAndSettle();
    expect(calls.singleWhere((c) => c.method == 'pinClipboardShortcut').arguments, {'mode': 'pull'});
  });

  testWidgets('unsupported launcher and overlay settings lead to manual guidance', (tester) async {
    await openHome(tester, shortcutSupported: false, openSettings: false);
    await tap(tester, '设置');
    await tap(tester, '剪贴板');
    expect(find.text('添加'), findsNothing);
    expect(find.textContaining('当前桌面不支持'), findsOneWidget);
    await tap(tester, '显示在其他应用上层');
    expect(find.textContaining('无法打开权限页'), findsOneWidget);
    expect(calls.where((c) => c.method == 'pinClipboardShortcut'), isEmpty);
  });

  for (final entry in ['首页', '设置']) {
    for (final mode in ['push', 'pull']) {
      testWidgets('$entry requests $mode and confirms on resume without clipboard access', (tester) async {
        final label = mode == 'pull' ? '拉取剪贴板' : '发手机剪贴板';
        Map<String, String>? status;
        var reads = 0;
        await openHome(tester, shortcutCheck: () => status, onClipboardRead: () => reads++);
        if (entry == '首页') {
          await tap(tester, '桌面快捷方式');
          await tester.tap(find.widgetWithText(ListTile, label));
        } else {
          await tap(tester, '设置');
          await tap(tester, '剪贴板');
          final button = find.text('添加').at(mode == 'pull' ? 0 : 1);
          await tester.ensureVisible(button);
          await tester.tap(button);
        }
        await tester.pumpAndSettle();
        expect(find.textContaining('已请求添加「$label」'), findsOneWidget);
        expect(find.textContaining('已固定'), findsNothing);
        tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.inactive);
        status = {'mode': mode, 'state': 'pinned', 'label': label};
        tester.binding.handleAppLifecycleStateChanged(AppLifecycleState.resumed);
        await tester.pumpAndSettle();
        expect(find.textContaining('「$label」已固定'), findsOneWidget);
        expect(calls.singleWhere((c) => c.method == 'pinClipboardShortcut').arguments, {'mode': mode});
        expect(calls.any((c) => ['pullClipboardFromPc', 'pushClipboardToPc'].contains(c.method)), isFalse);
        expect(reads, 0);
      });
    }
  }

  testWidgets('unknown launcher support remains retryable', (tester) async {
    await openHome(tester, shortcutSupported: null);
    await tap(tester, '设置');
    await tap(tester, '剪贴板');
    expect(find.textContaining('当前桌面不支持'), findsNothing);
    await tap(tester, '未能确认桌面支持情况，点此重试');
    expect(calls.where((c) => c.method == 'isPinShortcutSupported'), hasLength(2));
  });

  testWidgets('startup reconciles OS pin without requesting or reading again', (tester) async {
    await openHome(tester, shortcutCheck: () => {'state': 'pinned', 'label': '拉取剪贴板'},
        onClipboardRead: () => fail('clipboard access during startup'));
    expect(find.textContaining('「拉取剪贴板」已固定'), findsOneWidget);
    expect(calls.where((c) => c.method == 'pinClipboardShortcut'), isEmpty);
  });

  for (final (state, message) in [
    ('unsupported', '当前桌面不支持'),
    ('denied', '系统拒绝了'),
    ('not_accepted', '桌面未受理'),
    ('failed', '无法发起'),
  ]) {
    testWidgets('home handles $state and offers permission guidance', (tester) async {
      await openHome(tester, shortcutRequest: (_) => state, openSettings: false);
      await tap(tester, '桌面快捷方式');
      await tester.tap(find.widgetWithText(ListTile, '拉取剪贴板'));
      await tester.pumpAndSettle();
      expect(find.textContaining(message), findsOneWidget);
      expect(find.textContaining('已固定'), findsNothing);
      await tap(tester, '应用设置');
      expect(find.textContaining('请在系统设置中打开'), findsOneWidget);
    });
  }

  testWidgets('retry existing pin explicitly and guide on missing confirmation', (tester) async {
    await openHome(tester, shortcutRequest: (call) => call.arguments['retry'] == true ? 'requested' : 'existing');
    await tap(tester, '桌面快捷方式');
    await tester.tap(find.widgetWithText(ListTile, '发手机剪贴板'));
    await tester.pumpAndSettle();
    expect(calls.where((c) => c.method == 'pinClipboardShortcut'), hasLength(1));
    await tap(tester, '重新请求');
    expect(calls.lastWhere((c) => c.method == 'pinClipboardShortcut').arguments, {'mode': 'push', 'retry': true});
    await tester.pump(const Duration(seconds: 1));
    await tester.pumpAndSettle();
    expect(find.textContaining('未能确认'), findsOneWidget);
    expect(find.textContaining('拒绝'), findsNothing);
    await tap(tester, '应用设置');
    expect(calls.where((c) => c.method == 'openShortcutSettings'), hasLength(1));
  });

  testWidgets('theme mode and accent restore after app recreation', (tester) async {
    await openHome(tester);
    await tap(tester, '设置');
    await tap(tester, '通知与外观');
    await tap(tester, '深色');
    await tap(tester, '玫瑰红');
    expect(calls.where((c) => c.method == 'saveConfig').map((c) => c.arguments), [
      {'theme_mode': 'dark'}, {'seed_color': 0xFFE11D48},
    ]);
    await tester.pumpWidget(const SizedBox.shrink());
    await tester.pumpWidget(const AirClipApp());
    await tester.pumpAndSettle();
    expect(tester.widget<MaterialApp>(find.byType(MaterialApp)).themeMode, ThemeMode.dark);
    await tap(tester, '设置');
    await tap(tester, '通知与外观');
    expect(tester.widget<Text>(find.text('玫瑰红')).style?.fontWeight, FontWeight.w700);
  });

  testWidgets('rename and network settings write only their own fields', (tester) async {
    await openHome(tester);
    await tap(tester, '设置');
    await tap(tester, '本机与设备');
    await tester.enterText(find.byType(TextField), '新名称');
    await tap(tester, '保存本机名称');
    await tester.pageBack();
    await tester.pumpAndSettle();
    expect(find.textContaining('已配对 · 新名称'), findsOneWidget);
    await tap(tester, '网络与传输');
    await tester.enterText(find.byType(TextField).first, 'https://example.invalid');
    await tap(tester, '保存并测试连接');
    expect(calls.where((c) => c.method == 'saveConfig').map((c) => c.arguments), [
      {'device_name': '新名称'},
      {'server_url': 'https://example.invalid', 'token': 'test-only'},
    ]);
  });

  testWidgets('missing pin cannot silently redirect to another peer', (tester) async {
    await openHome(tester, devices: [b], defaultId: 'a');
    await tap(tester, '任意文件');
    expect(row('a'), findsNothing);
    await tester.tap(row('b'));
    await tester.pumpAndSettle();
    expect(targetOf('sendUris'), 'b');
  });
}
