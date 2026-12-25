import 'dart:convert';
import 'dart:typed_data';

import 'package:delivery_kit/delivery_kit.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gofilament_admin/gofilament_admin.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

Map<String, dynamic> job(String id, String status,
        {String proof = '', int collect = 245000}) =>
    {
      'id': id,
      'number': 'ORD-$id',
      'status': status,
      'customer': 'Ayesha',
      'phone': '077 123 4567',
      'address': '12 Galle Road, Colombo',
      'items': ['2 × Chicken kottu'],
      'collect': collect,
      'proof': proof,
    };

/// The server's delivery API, in memory.
class FakeDelivery {
  FakeDelivery(this.jobs, [this.may = const {}]);

  /// What else the board allows.
  final Map<String, bool> may;

  final List<Map<String, dynamic>> jobs;
  final calls = <String>[];
  final bodies = <Map<String, dynamic>>[];
  bool onDuty = true;
  String? refuse;

  http.Response _json(Object body, [int status = 200]) =>
      http.Response(json.encode(body), status,
          headers: {'content-type': 'application/json; charset=utf-8'});

  Object _home() => {
        'me': {
          'name': 'Kamal',
          'on_duty': onDuty,
          'to_hand_in': 100000,
          'pay': 0
        },
        'jobs': jobs,
      };

  Object _board() => {
        'jobs': jobs,
        'carriers': [
          {
            'id': '5',
            'name': 'Kamal',
            'kind': 'driver',
            'out': 0,
            'on_duty': true
          },
          {
            'id': '6',
            'name': 'Sunil',
            'kind': 'driver',
            'out': 2,
            'on_duty': false
          },
        ],
        'may_assign': true,
        ...may,
      };

  Future<http.Response> _handle(http.Request r) async {
    final path = r.url.path.replaceFirst('/app/api/delivery', '');
    calls.add('${r.method} $path');
    if (r.body.isNotEmpty) {
      bodies.add(Map<String, dynamic>.from(json.decode(r.body) as Map));
    }
    if (path == '/driver/duty') {
      onDuty = bodies.last['on_duty'] as bool;
      return _json(_home());
    }
    if (path == '/driver/history') {
      return _json({
        'jobs': [job('1', 'delivered')],
        'more': false
      });
    }
    if (path == '/board/assign') {
      final refused = <Map<String, String>>[];
      for (final id in bodies.last['jobs'] as List) {
        if (id == refuse) {
          refused.add({'id': '$id', 'error': "isn't ready yet"});
        } else {
          jobs.firstWhere((j) => j['id'] == id)['status'] = 'out';
        }
      }
      return _json({
        'board': _board(),
        'assigned': (bodies.last['jobs'] as List).length - refused.length,
        'refused': refused
      });
    }
    final m = RegExp(r'^/(driver|board)/jobs/(\w+)/(\w+)$').firstMatch(path);
    if (m != null) {
      jobs.firstWhere((j) => j['id'] == m.group(2))['status'] = m.group(3);
    }
    return _json(path.startsWith('/board') ? _board() : _home());
  }

  AdminApi api() => AdminApi(
      baseUrl: 'http://shop.test/app',
      client: MockClient(_handle),
      store: MemorySessionStore())
    ..token = 't';
}

Future<void> show(WidgetTester tester, Widget screen, Size size) async {
  tester.view.physicalSize = size;
  tester.view.devicePixelRatio = 1;
  addTearDown(tester.view.reset);
  await tester.pumpWidget(MaterialApp(home: Scaffold(body: screen)));
  await tester.pumpAndSettle();
  // the refresh timer stops with the screen
  addTearDown(() => tester.pumpWidget(const SizedBox()));
}

const phone = Size(390, 844);

void main() {
  testWidgets('a driver finds, calls and finishes a delivery', (tester) async {
    final opened = <String>[];
    final opener = openLink;
    addTearDown(() => openLink = opener);
    openLink = (url) async {
      opened.add(url);
      return true;
    };
    final fake = FakeDelivery([job('7', 'out')]);
    await show(tester, DriverScreen(api: fake.api()), phone);
    expect(find.text('Ayesha'), findsOneWidget);
    expect(tester.widget<Text>(find.byKey(const Key('driver-collect-7'))).data,
        contains('2,450.00'));
    expect(tester.widget<Text>(find.byKey(const Key('driver-to-hand-in'))).data,
        contains('1,000.00'));

    await tester.tap(find.byKey(const Key('driver-map-7')));
    await tester.tap(find.byKey(const Key('driver-call-7')));
    expect(opened.first, contains('destination=12%20Galle%20Road'));
    expect(opened.last, 'tel:0771234567');

    await tester.tap(find.byKey(const Key('driver-delivered-7')));
    await tester.pumpAndSettle();
    expect(fake.calls, contains('POST /driver/jobs/7/delivered'));
    expect(find.byKey(const Key('driver-done-7')), findsOneWidget);
    expect(find.byKey(const Key('driver-empty')), findsOneWidget);

    await tester.tap(find.byKey(const Key('driver-duty')));
    await tester.pumpAndSettle();
    expect(find.text('Off duty'), findsOneWidget);

    await tester.tap(find.text('History'));
    await tester.pumpAndSettle();
    expect(find.byKey(const Key('driver-done-1')), findsOneWidget);
  });

  testWidgets('a delivery that needs a photo sends it', (tester) async {
    final camera = takeProofPhoto;
    addTearDown(() => takeProofPhoto = camera);
    Uint8List? photo;
    takeProofPhoto = () async => photo;
    final fake = FakeDelivery([job('7', 'out', proof: 'photo')]);
    await show(tester, DriverScreen(api: fake.api()), phone);
    // closing the camera delivers nothing
    await tester.tap(find.byKey(const Key('driver-delivered-7')));
    await tester.pumpAndSettle();
    expect(fake.bodies, isEmpty);
    photo = Uint8List.fromList([1, 2, 3]);
    await tester.tap(find.byKey(const Key('driver-delivered-7')));
    await tester.pumpAndSettle();
    expect(fake.bodies.single, {'image': 'AQID'});
  });

  testWidgets('a delivery that needs a signature sends it', (tester) async {
    final fake = FakeDelivery([job('7', 'out', proof: 'signature')]);
    await show(tester, DriverScreen(api: fake.api()), phone);
    await tester.tap(find.byKey(const Key('driver-delivered-7')));
    await tester.pumpAndSettle();
    final ok = find.byKey(const Key('signature-ok'));
    expect(tester.widget<FilledButton>(ok).onPressed, isNull);
    await tester.drag(
        find.byKey(const Key('signature-pad')), const Offset(80, 20));
    await tester.enterText(
        find.byKey(const Key('signature-receiver')), 'Her brother');
    await tester.pumpAndSettle();
    await tester.runAsync(() async {
      await tester.tap(ok);
      await Future<void>.delayed(const Duration(milliseconds: 300));
    });
    await tester.pumpAndSettle();
    expect(fake.bodies.single['receiver'], 'Her brother');
    // a PNG
    expect(base64Decode(fake.bodies.single['image'] as String).sublist(1, 4),
        utf8.encode('PNG'));
  });

  testWidgets('a delivery that needs the code asks for it', (tester) async {
    final fake = FakeDelivery([job('7', 'out', proof: 'code')]);
    await show(tester, DriverScreen(api: fake.api()), phone);
    await tester.tap(find.byKey(const Key('driver-delivered-7')));
    await tester.pumpAndSettle();
    await tester.enterText(find.byKey(const Key('delivery-ask')), '4821');
    await tester.pump();
    await tester.tap(find.byKey(const Key('delivery-ask-ok')));
    await tester.pumpAndSettle();
    expect(fake.bodies.single, {'code': '4821'});
  });

  testWidgets("a driver says why they couldn't deliver", (tester) async {
    final fake = FakeDelivery([job('7', 'out')]);
    await show(tester, DriverScreen(api: fake.api()), phone);
    await tester.ensureVisible(find.byKey(const Key('driver-failed-7')));
    await tester.tap(find.byKey(const Key('driver-failed-7')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Wrong address'));
    await tester.pump();
    await tester.tap(find.byKey(const Key('delivery-ask-ok')));
    await tester.pumpAndSettle();
    expect(fake.bodies.single, {'reason': 'Wrong address'});
  });

  testWidgets('staff give several deliveries to a driver at once',
      (tester) async {
    final fake = FakeDelivery([
      job('1', 'ready'),
      job('2', 'ready'),
      job('3', 'failed'),
      job('4', 'out')
    ])
      ..refuse = '2';
    await show(tester, DispatchBoard(api: fake.api()), const Size(1280, 800));
    expect(find.text('Ready to go (2)'), findsOneWidget);
    expect(find.byKey(const Key('board-pick-4')), findsNothing);
    for (final id in ['1', '2', '3']) {
      await tester.tap(find.byKey(Key('board-pick-$id')));
      await tester.pump();
    }
    await tester.tap(find.byKey(const Key('board-give')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('board-carrier-5')));
    await tester.pumpAndSettle();
    expect(fake.bodies.last['jobs'], ['1', '2', '3']);
    expect(fake.bodies.last['carrier'], '5');
    // the one refused is named, and stays chosen to try again
    expect(find.text("ORD-2: isn't ready yet"), findsOneWidget);
    await tester.tap(find.text('OK'));
    await tester.pumpAndSettle();
    expect(find.text('On the way (3)'), findsOneWidget);
    expect(find.text('1 chosen'), findsOneWidget);
  });

  testWidgets('the board has tabs on a phone', (tester) async {
    final fake = FakeDelivery([job('1', 'ready'), job('4', 'out')]);
    await show(tester, DispatchBoard(api: fake.api()), phone);
    await tester.ensureVisible(find.text('On the way (1)'));
    await tester.pumpAndSettle();
    await tester.tap(find.text('On the way (1)'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('board-menu-4')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Delivered').last);
    await tester.pumpAndSettle();
    expect(fake.calls, contains('POST /board/jobs/4/delivered'));
  });

  testWidgets('a company sees whose job it is and can decline it',
      (tester) async {
    final fake = FakeDelivery([
      {...job('1', 'offered'), 'shop': 'Sweet Corner'},
      job('2', 'assigned'),
      job('3', 'failed'),
    ], {
      'may_decline': true
    });
    await show(tester, DispatchBoard(api: fake.api()), const Size(1400, 900));
    expect(find.text('New (1)'), findsOneWidget);
    expect(find.text('To collect (1)'), findsOneWidget);
    expect(find.text('Sweet Corner'), findsOneWidget);
    // one that came back is the shop's to send again
    expect(find.byKey(const Key('board-pick-3')), findsNothing);
    await tester.tap(find.byKey(const Key('board-menu-1')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Decline'));
    await tester.pumpAndSettle();
    await tester.enterText(find.byKey(const Key('board-reason')), 'Too far');
    await tester.tap(find.byKey(const Key('board-reason-ok')));
    await tester.pumpAndSettle();
    expect(fake.calls, contains('POST /board/jobs/1/decline'));
    expect(fake.bodies.last['reason'], 'Too far');
  });

  testWidgets('a shop says when a company collected an order', (tester) async {
    final fake = FakeDelivery(
        [job('1', 'offered'), job('2', 'assigned')], {'may_hand_over': true});
    await show(tester, DispatchBoard(api: fake.api()), const Size(1400, 900));
    expect(find.text('With a company (2)'), findsOneWidget);
    // it can't leave before the company accepts it
    await tester.tap(find.byKey(const Key('board-menu-1')));
    await tester.pumpAndSettle();
    expect(find.text('It has left'), findsNothing);
    await tester.tap(find.text('Take it back'));
    await tester.pumpAndSettle();
    expect(fake.calls, contains('POST /board/jobs/1/back'));
    await tester.tap(find.byKey(const Key('board-menu-2')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('It has left'));
    await tester.pumpAndSettle();
    expect(fake.calls, contains('POST /board/jobs/2/left'));
  });
}
