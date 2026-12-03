import 'package:drift/drift.dart' show OrderingTerm, Value;
import 'package:flutter_test/flutter_test.dart';
import 'package:quest_log/core/database/app_database.dart';
import 'package:quest_log/features/itflow/itflow_api.dart';
import 'package:quest_log/features/itflow/itflow_links.dart';

import '../../helpers/test_database.dart';

void main() {
  late AppDatabase db;

  setUp(() => db = createTestDatabase());
  tearDown(() => db.close());

  Future<Customer> customer(String name, {int? client}) => db
      .into(db.customers)
      .insertReturning(
        CustomersCompanion.insert(name: name, itflowClientId: Value(client)),
      );

  const clients = [
    ItflowClient(id: 1, name: 'beispiel gmbh '),
    ItflowClient(id: 2, name: 'Muster AG'),
    ItflowClient(id: 3, name: 'Alt & Bewährt KG'),
    ItflowClient(id: 4, name: 'Ehemalige OHG', archived: true),
    ItflowClient(id: 5, name: '  '),
  ];

  test('links customers with the same name and creates the rest', () async {
    final beispiel = await customer('Beispiel GmbH');
    await customer('Alter Name', client: 3);
    final plan = planClientImport(await db.select(db.customers).get(), clients);
    expect(plan.link.map((l) => (l.$1.id, l.$2.id)), [(beispiel.id, 1)]);
    expect(plan.create.map((c) => c.id), [2]);

    await applyClientImport(db, plan);
    final all = await (db.select(
      db.customers,
    )..orderBy([(t) => OrderingTerm(expression: t.name)])).get();
    expect(
      [for (final c in all) (c.name, c.itflowClientId)],
      [('Alter Name', 3), ('Beispiel GmbH', 1), ('Muster AG', 2)],
    );
    expect(all.last.color, isNotNull);

    // Nothing left to do the second time.
    expect(
      planClientImport(await db.select(db.customers).get(), clients).isEmpty,
      isTrue,
    );
  });
}
