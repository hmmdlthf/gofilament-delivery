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
  FakeDelivery(this.jobs, [this.may = const {}, this.couriers = const []]);

  final List<Map<String, dynamic>> couriers;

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
          ...couriers,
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
    if (path == '/board/suggest') {
      return _json({
        'suggestions': [
          {
            'id': '1',
            'place': {'id': '45', 'name': 'Kohuwala, Colombo'},
            'contents': '2 × Chicken kottu'
          },
          {'id': '2', 'place': null, 'contents': 'Rice'},
        ]
      });
    }
    if (path == '/board/courier-places') {
      return _json({
        'places': [
          {'id': '9', 'name': 'Galle, Galle'}
        ]
      });
    }
    if (path == '/board/labels') {
      return _json({'pdf': base64Encode(utf8.encode('%PDF-1'))});
    }
    if (path == '/board/pickup') {
      return _json({'answer': 'A rider will come today.'});
    }
    if (path.endsWith('/send')) {
      final id = path.split('/')[3];
      if (id == refuse) {
        return _json(
            {'error': "Koombiyo doesn't know this phone number."}, 422);
      }
      jobs.firstWhere((j) => j['id'] == id)
        ..['status'] = 'assigned'
        ..['tracking'] = '100$id'
        ..['carrier'] = couriers.first;
      return _json(_board());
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
      {
        ...job('1', 'offered'),
        'shop': 'Sweet Corner',
        'answer_by': '2027-01-02T10:05:00',
        'pay': 25000,
      },
      job('2', 'assigned'),
      job('3', 'failed'),
    ], {
      'may_decline': true
    });
    await show(tester, DispatchBoard(api: fake.api()), const Size(1400, 900));
    expect(find.text('New (1)'), findsOneWidget);
    expect(find.text('To collect (1)'), findsOneWidget);
    expect(find.text('Sweet Corner'), findsOneWidget);
    expect(find.text('Answer by ${clock(DateTime(2027, 1, 2, 10, 5))}'),
        findsOneWidget);
    expect(find.textContaining('Delivery charge'), findsOneWidget);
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

  testWidgets("a driver and staff say when their own customer's job left",
      (tester) async {
    Map<String, dynamic> own() =>
        {...job('1', 'assigned'), 'may_collect': true};
    final fake = FakeDelivery([own(), job('2', 'assigned')]);
    await show(tester, DriverScreen(api: fake.api()), const Size(400, 1600));
    expect(find.byKey(const Key('driver-collected-1')), findsOneWidget);
    await tester.tap(find.byKey(const Key('driver-collected-1')));
    await tester.pumpAndSettle();
    expect(fake.calls, contains('POST /driver/jobs/1/collected'));

    final board =
        FakeDelivery([own(), job('2', 'assigned')], {'may_decline': true});
    await show(tester, DispatchBoard(api: board.api()), const Size(1400, 900));
    await tester.tap(find.byKey(const Key('board-menu-2')));
    await tester.pumpAndSettle();
    expect(find.text('It has left'), findsNothing);
    await tester.tapAt(const Offset(5, 5));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('board-menu-1')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('It has left'));
    await tester.pumpAndSettle();
    expect(board.calls, contains('POST /board/jobs/1/collected'));
  });

  testWidgets('a shop says when a company collected an order', (tester) async {
    final fake = FakeDelivery([
      {...job('1', 'offered'), 'answer_by': '2027-01-02T10:05:00'},
      job('2', 'assigned'),
    ], {
      'may_hand_over': true
    });
    await show(tester, DispatchBoard(api: fake.api()), const Size(1400, 900));
    expect(find.text('Answer by ${clock(DateTime(2027, 1, 2, 10, 5))}'),
        findsOneWidget);
    expect(find.text('To be collected (2)'), findsOneWidget);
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

  testWidgets('orders are sent with an outside courier', (tester) async {
    final saved = <String>[];
    final save = adminSaveFile;
    addTearDown(() => adminSaveFile = save);
    adminSaveFile = (name, bytes, type) async {
      saved.add('$name ${utf8.decode(bytes)}');
      return true;
    };
    final fake = FakeDelivery([
      job('1', 'ready'),
      job('2', 'ready'),
    ], {
      'may_hand_over': true
    }, [
      {
        'id': 'company:3',
        'name': 'Koombiyo',
        'kind': 'courier',
        'out': 0,
        'on_duty': true,
        'vehicles': ['Bike', 'Lorry']
      }
    ]);
    await show(tester, DispatchBoard(api: fake.api()), const Size(1400, 900));
    Future<void> tap(String key) async {
      await tester.tap(find.byKey(Key(key)));
      await tester.pumpAndSettle();
    }

    expect(find.byKey(const Key('board-labels')), findsNothing);
    await tap('board-pick-1');
    await tap('board-pick-2');
    await tap('board-give');
    await tap('board-carrier-company:3');
    expect(find.text('Kohuwala, Colombo'), findsOneWidget);
    // nothing is sent before every order has a city
    await tap('courier-send');
    expect(find.text('Choose the city.'), findsOneWidget);
    expect(fake.calls.where((c) => c.endsWith('/send')), isEmpty);
    await tap('courier-city-2');
    await tester.enterText(find.byKey(const Key('courier-find')), 'gal');
    await tester.pump(const Duration(milliseconds: 400));
    await tester.pumpAndSettle();
    await tap('courier-place-9');
    // the one refused stays, with the reason
    fake.refuse = '2';
    await tap('courier-send');
    expect(
        find.text("Koombiyo doesn't know this phone number."), findsOneWidget);
    expect(find.byKey(const Key('courier-city-1')), findsNothing);
    fake.refuse = null;
    await tap('courier-send');
    expect(fake.bodies.last, containsPair('to', '9'));
    expect(fake.bodies.last, containsPair('contents', 'Rice'));
    expect(find.text('2 booked with Koombiyo'), findsOneWidget);
    expect(find.text('Parcel 1001'), findsOneWidget);

    await tap('board-labels');
    expect(saved, ['labels.pdf %PDF-1']);
    await tap('board-pickup-company:3');
    await tap('pickup-ask');
    expect(fake.bodies.last, containsPair('parcels', 2));
    expect(fake.bodies.last, containsPair('vehicle', 'Bike'));
    expect(find.text('A rider will come today.'), findsOneWidget);
    await tester.tap(find.text('OK'));
    await tester.pumpAndSettle();

    // on the road only the courier has it: it can come back, not move
    fake.jobs.first
      ..['status'] = 'out'
      ..['progress'] = 'Out for delivery';
    await tester.tap(find.byTooltip('Refresh'));
    await tester.pumpAndSettle();
    expect(find.text('Out for delivery'), findsOneWidget);
    await tap('board-menu-1');
    expect(find.text('Give to someone else'), findsNothing);
    expect(find.text('It came back'), findsOneWidget);
  });
}
