import 'dart:math';

import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../../core/api/api_client.dart';
import '../connections/connection_state.dart';

int _int(Object? v) => v is num ? v.toInt() : 0;
String _str(Object? v) => v is String ? v : '';
DateTime? _time(Object? v) =>
    v is String ? DateTime.tryParse(v)?.toLocal() : null;

Map<String, Object?> _map(Object? v) {
  if (v is Map) return v.cast<String, Object?>();
  throw const ApiException(ApiException.badResponse);
}

List<Map<String, Object?>> _list(Object? v) {
  if (v is! List) throw const ApiException(ApiException.badResponse);
  return [
    for (final e in v)
      if (e is Map) e.cast<String, Object?>(),
  ];
}

/// State of the server's copy of the ITFlow data.
class ItflowStatus {
  const ItflowStatus({
    required this.configured,
    this.lastSuccess,
    this.lastAttempt,
    this.problem = '',
    this.syncing = false,
    this.clients = 0,
    this.tickets = 0,
  });

  factory ItflowStatus.fromJson(Map<String, Object?> j) => ItflowStatus(
    configured: j['configured'] == true,
    lastSuccess: _time(j['last_success']),
    lastAttempt: _time(j['last_attempt']),
    problem: _str(j['problem']),
    syncing: j['syncing'] == true,
    clients: _int(j['clients']),
    tickets: _int(j['tickets']),
  );

  final bool configured;
  final DateTime? lastSuccess;
  final DateTime? lastAttempt;

  /// Code of the last sync's problem; empty when it worked.
  final String problem;
  final bool syncing;
  final int clients;
  final int tickets;
}

/// German text for a sync problem code.
String itflowProblemText(String code) => switch (code) {
  'unauthorized' => 'ITFlow lehnt den API-Schlüssel ab.',
  'forbidden' => 'Dem API-Schlüssel fehlen Rechte in ITFlow.',
  'outdated' => 'Die ITFlow-Version ist zu alt, eine benötigte Funktion fehlt.',
  'empty_result' =>
    'ITFlow hat plötzlich nichts geliefert. Die bisherigen Daten bleiben.',
  'unreachable' => 'ITFlow ist nicht erreichbar.',
  'database' => 'Die Datenbank des Servers meldet einen Fehler.',
  _ => 'Abgleich fehlgeschlagen ($code).',
};

class ItflowClient {
  const ItflowClient({
    required this.id,
    required this.name,
    this.abbreviation = '',
    this.archived = false,
  });

  factory ItflowClient.fromJson(Map<String, Object?> j) => ItflowClient(
    id: _int(j['id']),
    name: _str(j['name']),
    abbreviation: _str(j['abbreviation']),
    archived: j['archived'] == true,
  );

  final int id;
  final String name;
  final String abbreviation;
  final bool archived;
}

class ItflowTicket {
  const ItflowTicket({
    required this.id,
    required this.number,
    required this.subject,
    this.clientId,
    this.statusName = '',
    this.priority = '',
    this.open = true,
  });

  factory ItflowTicket.fromJson(Map<String, Object?> j) => ItflowTicket(
    id: _int(j['id']),
    clientId: j['client_id'] is num ? _int(j['client_id']) : null,
    number: _str(j['number']),
    subject: _str(j['subject']),
    statusName: _str(j['status_name']),
    priority: _str(j['priority']),
    open: j['open'] == true,
  );

  final int id;
  final int? clientId;
  final String number;
  final String subject;
  final String statusName;
  final String priority;

  /// Whether time can still be booked on it.
  final bool open;
}

/// Result of a time booking.
class BookingReceipt {
  const BookingReceipt({required this.replyId, required this.replayed});

  /// ID of the internal reply in ITFlow.
  final int replyId;

  /// True when the server had already booked this earlier.
  final bool replayed;
}

/// Random UUID (version 4) that names one booking. Sending the same ID
/// again never books twice.
String newBookingId([Random? random]) {
  final r = random ?? Random.secure();
  final b = List<int>.generate(16, (_) => r.nextInt(256));
  b[6] = (b[6] & 0x0f) | 0x40;
  b[8] = (b[8] & 0x3f) | 0x80;
  final hex = [for (final x in b) x.toRadixString(16).padLeft(2, '0')].join();
  return '${hex.substring(0, 8)}-${hex.substring(8, 12)}-'
      '${hex.substring(12, 16)}-${hex.substring(16, 20)}-${hex.substring(20)}';
}

/// The ITFlow part of the Quest-Log server API.
class ItflowApi {
  const ItflowApi(this._client);

  final ApiClient _client;

  Future<ItflowStatus> status() async => ItflowStatus.fromJson(
    _map(await _client.request('GET', '/api/v1/itflow/status')),
  );

  Future<List<ItflowClient>> clients() async {
    final json = _map(await _client.request('GET', '/api/v1/itflow/clients'));
    return [for (final c in _list(json['clients'])) ItflowClient.fromJson(c)];
  }

  Future<List<ItflowTicket>> tickets({
    int? clientId,
    bool includeClosed = false,
  }) async {
    final json = _map(
      await _client.request(
        'GET',
        '/api/v1/itflow/tickets',
        query: {
          if (clientId != null) 'client_id': '$clientId',
          if (includeClosed) 'include_closed': 'true',
        },
      ),
    );
    return [for (final t in _list(json['tickets'])) ItflowTicket.fromJson(t)];
  }

  /// Asks the server to sync now. False when a sync ran less than a minute
  /// ago or is still running.
  Future<bool> requestSync() async =>
      _map(await _client.request('POST', '/api/v1/itflow/sync'))['started'] ==
      true;

  /// Books [minutes] with [note] as an internal reply on the ticket.
  Future<BookingReceipt> bookTime({
    required String bookingId,
    required int ticketId,
    required int minutes,
    required String note,
  }) async {
    final json = _map(
      await _client.request(
        'POST',
        '/api/v1/itflow/tickets/$ticketId/time',
        body: {'booking_id': bookingId, 'minutes': minutes, 'note': note},
      ),
    );
    return BookingReceipt(
      replyId: _int(json['reply_id']),
      replayed: json['replayed'] == true,
    );
  }
}

// Server errors are answers, not hiccups: retrying them would only repeat
// the request.
Duration? _noRetry(int retryCount, Object error) => null;

final itflowApiProvider = Provider<ItflowApi>(
  (ref) => ItflowApi(ref.watch(apiClientProvider)),
);

/// ITFlow status, or null when not signed in.
final itflowStatusProvider = FutureProvider.autoDispose<ItflowStatus?>((
  ref,
) async {
  final account = await ref.watch(connectionProvider.future);
  if (!account.signedIn) return null;
  return ref.watch(itflowApiProvider).status();
}, retry: _noRetry);

final itflowClientsProvider = FutureProvider.autoDispose<List<ItflowClient>>(
  (ref) => ref.watch(itflowApiProvider).clients(),
  retry: _noRetry,
);

/// Open tickets, of one client or (null) of all.
final itflowTicketsProvider = FutureProvider.autoDispose
    .family<List<ItflowTicket>, int?>(
      (ref, clientId) =>
          ref.watch(itflowApiProvider).tickets(clientId: clientId),
      retry: _noRetry,
    );
