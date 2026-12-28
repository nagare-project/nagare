use std::collections::{HashMap, HashSet, VecDeque};

use serde::{Deserialize, Serialize};

const MAX_SEEN_OPS: usize = 4096;
const MAX_RECONCILE_PERMITS: usize = 4096;
const MAX_JOB_ID_BYTES: usize = 64;

/// Validates a job identifier so it is a safe single lowercase path segment
/// across Unix and Windows (rejecting reserved DOS device names).
pub fn is_valid_job_id(id: &str) -> bool {
    if id.is_empty() || id.len() > MAX_JOB_ID_BYTES {
        return false;
    }
    let bytes = id.as_bytes();
    if !(bytes[0].is_ascii_lowercase() || bytes[0].is_ascii_digit()) {
        return false;
    }
    if !bytes
        .iter()
        .all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || *b == b'_' || *b == b'-')
    {
        return false;
    }
    !is_windows_reserved_name(id)
}

fn is_windows_reserved_name(s: &str) -> bool {
    matches!(
        s,
        "con"
            | "prn"
            | "aux"
            | "nul"
            | "com1"
            | "com2"
            | "com3"
            | "com4"
            | "com5"
            | "com6"
            | "com7"
            | "com8"
            | "com9"
            | "lpt1"
            | "lpt2"
            | "lpt3"
            | "lpt4"
            | "lpt5"
            | "lpt6"
            | "lpt7"
            | "lpt8"
            | "lpt9"
    )
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum RecoveryPhase {
    AwaitingReconcile,
    Reconciled,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ReconcilePermit {
    pub job_id: String,
    pub infohash: String,
    pub generation: u64,
    pub wanted: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ReconcileRequest {
    pub instance: String,
    #[serde(default)]
    pub permits: Vec<ReconcilePermit>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ReconcileResponse {
    pub state: RecoveryPhase,
    pub accepted: usize,
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum RecoveryError {
    InstanceMismatch,
    InvalidPermit(String),
    Conflict(String),
    ReconcileRequired,
    GenerationRegression,
    OpInFlight,
}

impl std::fmt::Display for RecoveryError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        match self {
            Self::InstanceMismatch => write!(f, "instance mismatch"),
            Self::InvalidPermit(msg) => write!(f, "invalid reconcile permit: {msg}"),
            Self::Conflict(msg) => write!(f, "reconcile conflict: {msg}"),
            Self::ReconcileRequired => write!(f, "download reconcile required"),
            Self::GenerationRegression => write!(f, "generation regression"),
            Self::OpInFlight => write!(f, "mutation operation already in flight"),
        }
    }
}

impl RecoveryError {
    pub fn code(&self) -> &'static str {
        match self {
            Self::InstanceMismatch => "ERR_INSTANCE_MISMATCH",
            Self::InvalidPermit(_) => "ERR_BAD_REQUEST",
            Self::Conflict(_) | Self::GenerationRegression | Self::OpInFlight => "ERR_CONFLICT",
            Self::ReconcileRequired => "ERR_RECONCILE_REQUIRED",
        }
    }
}

#[derive(Debug)]
pub struct RecoveryState {
    instance: String,
    phase: RecoveryPhase,
    permits_by_hash: HashMap<String, ReconcilePermit>,
    historical_job_by_hash: HashMap<String, String>,
    historical_hash_by_job: HashMap<String, String>,
    highest_generation: HashMap<String, u64>,
    inflight_ops: HashSet<String>,
    seen_ops: HashSet<String>,
    seen_ops_order: VecDeque<String>,
}

impl RecoveryState {
    pub fn new(instance: String) -> Self {
        Self {
            instance,
            phase: RecoveryPhase::AwaitingReconcile,
            permits_by_hash: HashMap::new(),
            historical_job_by_hash: HashMap::new(),
            historical_hash_by_job: HashMap::new(),
            highest_generation: HashMap::new(),
            inflight_ops: HashSet::new(),
            seen_ops: HashSet::new(),
            seen_ops_order: VecDeque::new(),
        }
    }

    pub fn phase(&self) -> RecoveryPhase {
        self.phase
    }

    pub fn is_reconciled(&self) -> bool {
        self.phase == RecoveryPhase::Reconciled
    }

    pub fn apply_reconcile(
        &mut self,
        req: ReconcileRequest,
    ) -> Result<ReconcileResponse, RecoveryError> {
        if req.instance != self.instance {
            return Err(RecoveryError::InstanceMismatch);
        }
        if req.permits.len() > MAX_RECONCILE_PERMITS {
            return Err(RecoveryError::InvalidPermit(
                "too many reconcile permits".to_owned(),
            ));
        }

        let mut next_by_hash: HashMap<String, ReconcilePermit> =
            HashMap::with_capacity(req.permits.len());
        let mut seen_jobs: HashSet<String> = HashSet::with_capacity(req.permits.len());

        for mut permit in req.permits {
            permit.job_id = permit.job_id.trim().to_owned();
            permit.infohash = permit.infohash.trim().to_ascii_lowercase();
            permit.wanted = permit.wanted.trim().to_ascii_lowercase();

            if !is_valid_job_id(&permit.job_id) {
                return Err(RecoveryError::InvalidPermit("invalid jobId".to_owned()));
            }
            if !is_valid_infohash(&permit.infohash) {
                return Err(RecoveryError::InvalidPermit("invalid infohash".to_owned()));
            }
            if permit.generation == 0 {
                return Err(RecoveryError::InvalidPermit(
                    "generation must be positive".to_owned(),
                ));
            }
            if !matches!(permit.wanted.as_str(), "run" | "pause" | "remove") {
                return Err(RecoveryError::InvalidPermit(
                    "wanted must be run, pause, or remove".to_owned(),
                ));
            }

            if !seen_jobs.insert(permit.job_id.clone()) {
                return Err(RecoveryError::Conflict("duplicate jobId".to_owned()));
            }
            if next_by_hash.contains_key(&permit.infohash) {
                return Err(RecoveryError::Conflict("duplicate infohash".to_owned()));
            }
            if let Some(prev_job) = self.historical_job_by_hash.get(&permit.infohash)
                && prev_job != &permit.job_id
            {
                return Err(RecoveryError::Conflict(
                    "infohash mapped to different jobId".to_owned(),
                ));
            }
            if let Some(prev_hash) = self.historical_hash_by_job.get(&permit.job_id)
                && prev_hash != &permit.infohash
            {
                return Err(RecoveryError::Conflict(
                    "jobId mapped to different infohash".to_owned(),
                ));
            }
            if let Some(prev) = self.permits_by_hash.get(&permit.infohash)
                && permit.generation < prev.generation
            {
                return Err(RecoveryError::GenerationRegression);
            }
            let gen_key = format!("download:{}", permit.infohash);
            if let Some(&prev_gen) = self.highest_generation.get(&gen_key)
                && permit.generation < prev_gen
            {
                return Err(RecoveryError::GenerationRegression);
            }

            next_by_hash.insert(permit.infohash.clone(), permit);
        }

        // Commit state only after every permit validates cleanly.
        for (hash, permit) in &next_by_hash {
            self.historical_job_by_hash
                .insert(hash.clone(), permit.job_id.clone());
            self.historical_hash_by_job
                .insert(permit.job_id.clone(), hash.clone());
            self.highest_generation
                .insert(format!("download:{hash}"), permit.generation);
        }
        let accepted = next_by_hash.len();
        self.permits_by_hash = next_by_hash;
        self.phase = RecoveryPhase::Reconciled;

        Ok(ReconcileResponse {
            state: self.phase,
            accepted,
        })
    }

    pub fn ensure_download_ready(&self) -> Result<(), RecoveryError> {
        if self.phase != RecoveryPhase::Reconciled {
            return Err(RecoveryError::ReconcileRequired);
        }
        Ok(())
    }

    /// Begin a guarded mutation scoped to a concrete canonical infohash.
    ///
    /// Returns `Ok(true)` if the exact operation already succeeded (idempotent replay),
    /// or `Ok(false)` when reserved in-flight (caller must call `finish_mutation`).
    pub fn begin_mutation(
        &mut self,
        scope: &str,
        canonical_hash: &str,
        generation: Option<u64>,
        op_id: Option<&str>,
        operation: &str,
    ) -> Result<bool, RecoveryError> {
        let hash = canonical_hash.to_ascii_lowercase();
        if let Some(gen_val) = generation {
            let gen_key = format!("{scope}:{hash}");
            if let Some(&prev_gen) = self.highest_generation.get(&gen_key)
                && gen_val < prev_gen
            {
                return Err(RecoveryError::GenerationRegression);
            }
        }

        if let Some(op_id) = op_id.map(str::trim).filter(|s| !s.is_empty()) {
            let key = self.op_key(scope, &hash, generation, operation, op_id);
            if self.seen_ops.contains(&key) {
                return Ok(true);
            }
            if !self.inflight_ops.insert(key) {
                return Err(RecoveryError::OpInFlight);
            }
        }
        Ok(false)
    }

    /// Complete a previously begun mutation.
    ///
    /// Only successful operations advance `highest_generation` and enter `seen_ops`.
    pub fn finish_mutation(
        &mut self,
        scope: &str,
        canonical_hash: &str,
        generation: Option<u64>,
        op_id: Option<&str>,
        operation: &str,
        succeeded: bool,
    ) {
        let hash = canonical_hash.to_ascii_lowercase();
        if let Some(op_id) = op_id.map(str::trim).filter(|s| !s.is_empty()) {
            let key = self.op_key(scope, &hash, generation, operation, op_id);
            self.inflight_ops.remove(&key);
            if succeeded && self.seen_ops.insert(key.clone()) {
                self.seen_ops_order.push_back(key);
                while self.seen_ops_order.len() > MAX_SEEN_OPS {
                    if let Some(oldest) = self.seen_ops_order.pop_front() {
                        self.seen_ops.remove(&oldest);
                    }
                }
            }
        }

        if succeeded && let Some(gen_val) = generation {
            let gen_key = format!("{scope}:{hash}");
            let entry = self.highest_generation.entry(gen_key).or_insert(gen_val);
            if gen_val > *entry {
                *entry = gen_val;
            }
        }
    }

    fn op_key(
        &self,
        scope: &str,
        hash: &str,
        generation: Option<u64>,
        operation: &str,
        op_id: &str,
    ) -> String {
        format!(
            "{}:{}:{}:{}:{}:{}",
            self.instance,
            scope,
            hash,
            generation.unwrap_or(0),
            operation,
            op_id
        )
    }
}

pub fn is_valid_infohash(s: &str) -> bool {
    s.len() == 40 && s.bytes().all(|b| b.is_ascii_hexdigit())
}

#[cfg(test)]
mod tests {
    use super::*;

    const HASH_A: &str = "0123456789abcdef0123456789abcdef01234567";
    const HASH_B: &str = "fedcba9876543210fedcba9876543210fedcba98";

    #[test]
    fn reconcile_empty_and_guards() {
        let mut st = RecoveryState::new("inst-1".to_owned());
        assert_eq!(st.phase(), RecoveryPhase::AwaitingReconcile);
        assert_eq!(
            st.ensure_download_ready().unwrap_err(),
            RecoveryError::ReconcileRequired
        );

        let res = st
            .apply_reconcile(ReconcileRequest {
                instance: "inst-1".to_owned(),
                permits: vec![],
            })
            .unwrap();
        assert_eq!(res.state, RecoveryPhase::Reconciled);
        assert_eq!(res.accepted, 0);
        assert!(st.ensure_download_ready().is_ok());
    }

    #[test]
    fn reconcile_rejects_mismatch_duplicates_and_regression() {
        let mut st = RecoveryState::new("inst-1".to_owned());

        assert_eq!(
            st.apply_reconcile(ReconcileRequest {
                instance: "other".to_owned(),
                permits: vec![],
            })
            .unwrap_err(),
            RecoveryError::InstanceMismatch
        );

        let err = st
            .apply_reconcile(ReconcileRequest {
                instance: "inst-1".to_owned(),
                permits: vec![
                    ReconcilePermit {
                        job_id: "j1".to_owned(),
                        infohash: HASH_A.to_owned(),
                        generation: 2,
                        wanted: "run".to_owned(),
                    },
                    ReconcilePermit {
                        job_id: "j2".to_owned(),
                        infohash: HASH_A.to_owned(),
                        generation: 2,
                        wanted: "run".to_owned(),
                    },
                ],
            })
            .unwrap_err();
        assert!(matches!(err, RecoveryError::Conflict(_)));

        st.apply_reconcile(ReconcileRequest {
            instance: "inst-1".to_owned(),
            permits: vec![ReconcilePermit {
                job_id: "j1".to_owned(),
                infohash: HASH_A.to_owned(),
                generation: 3,
                wanted: "pause".to_owned(),
            }],
        })
        .unwrap();

        // Generation regression fails
        assert_eq!(
            st.apply_reconcile(ReconcileRequest {
                instance: "inst-1".to_owned(),
                permits: vec![ReconcilePermit {
                    job_id: "j1".to_owned(),
                    infohash: HASH_A.to_owned(),
                    generation: 2,
                    wanted: "run".to_owned(),
                }],
            })
            .unwrap_err(),
            RecoveryError::GenerationRegression
        );

        // Changing jobId for existing infohash fails even if omitted in an intermediate reconcile.
        st.apply_reconcile(ReconcileRequest {
            instance: "inst-1".to_owned(),
            permits: vec![],
        })
        .unwrap();
        let err = st
            .apply_reconcile(ReconcileRequest {
                instance: "inst-1".to_owned(),
                permits: vec![ReconcilePermit {
                    job_id: "j-other".to_owned(),
                    infohash: HASH_A.to_owned(),
                    generation: 4,
                    wanted: "run".to_owned(),
                }],
            })
            .unwrap_err();
        assert!(matches!(err, RecoveryError::Conflict(_)));

        // Different hash is fine
        st.apply_reconcile(ReconcileRequest {
            instance: "inst-1".to_owned(),
            permits: vec![ReconcilePermit {
                job_id: "j2".to_owned(),
                infohash: HASH_B.to_owned(),
                generation: 1,
                wanted: "run".to_owned(),
            }],
        })
        .unwrap();
    }

    #[test]
    fn mutation_dedup_inflight_and_generation_guard() {
        let mut st = RecoveryState::new("inst-1".to_owned());
        // First begin reserves in-flight; concurrent duplicate is rejected with OpInFlight.
        assert!(
            !st.begin_mutation("download", HASH_A, Some(2), Some("op1"), "pause")
                .unwrap()
        );
        assert_eq!(
            st.begin_mutation("download", HASH_A, Some(2), Some("op1"), "pause")
                .unwrap_err(),
            RecoveryError::OpInFlight
        );
        // Failed finish releases in-flight without caching success or advancing generation.
        st.finish_mutation("download", HASH_A, Some(2), Some("op1"), "pause", false);
        assert!(
            !st.begin_mutation("download", HASH_A, Some(2), Some("op1"), "pause")
                .unwrap()
        );
        st.finish_mutation("download", HASH_A, Some(2), Some("op1"), "pause", true);

        // Successful replay returns true.
        assert!(
            st.begin_mutation("download", HASH_A, Some(2), Some("op1"), "pause")
                .unwrap()
        );
        // Same op_id on a different hash does NOT collide.
        assert!(
            !st.begin_mutation("download", HASH_B, Some(2), Some("op1"), "pause")
                .unwrap()
        );
        st.finish_mutation("download", HASH_B, Some(2), Some("op1"), "pause", true);

        assert_eq!(
            st.begin_mutation("download", HASH_A, Some(1), Some("op2"), "start")
                .unwrap_err(),
            RecoveryError::GenerationRegression
        );
        // Same hash in stream scope is isolated from download scope generation.
        assert!(
            !st.begin_mutation("stream", HASH_A, Some(1), Some("op1"), "pause")
                .unwrap()
        );
    }
}
