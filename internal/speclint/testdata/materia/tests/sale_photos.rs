use materia::migrate;

#[test]
fn sale_photo_migrations_apply_in_order() {
    let db = test_db();
    let applied = migrate::run(&db).unwrap();
    assert_eq!(applied, vec![502, 503]);
}
