pub fn run(db: &Db) -> Result<Vec<u32>, Error> {
    apply(db, &[502, 503])
}
