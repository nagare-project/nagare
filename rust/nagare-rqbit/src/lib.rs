pub mod recovery;
pub mod routes;
pub mod runtime;

#[cfg(target_os = "android")]
pub mod android;

pub const PROTOCOL_VERSION: u32 = 1;
pub const BUILD_ID: &str = "nagare-rqbit-v1";
