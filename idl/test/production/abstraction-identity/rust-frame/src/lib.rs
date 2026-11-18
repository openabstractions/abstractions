//! Shared framed-call contract. Implementations own transport, waiting and identity.
//!
//! A frame is one complete generated protocol document. Implementations enforce
//! one caller budget across connect/send/read, cancellation and frame-byte bounds.
//! Waiting cancellation does not cancel accepted work. An exchange error leaves
//! acceptance uncertain; callers reconcile where their capability supports it.
//! Calls must not be silently retried, rerouted or decoded by the transport.
//! Write completion confirms only the transport's submission semantics.
//! This crate performs no discovery or capability dispatch. Its one I/O is the
//! operating system's random source, for generated idempotency keys.

pub trait FrameTransport {
    type Error;
    fn write_frame(&self, frame: &[u8]) -> Result<(), Self::Error>;
    fn exchange_frame(&self, frame: &[u8]) -> Result<Vec<u8>, Self::Error>;

    /// Sends `frame` and returns the reply, as `exchange_frame` does. A transport
    /// whose peer advertised `timeout_ms` (IPC-S6) writes `timed_head`, the call's
    /// remaining milliseconds in ASCII decimal and `timed_tail` in place of
    /// `frame`. The default ignores the timed parts.
    fn exchange_frame_timed(
        &self,
        frame: &[u8],
        timed_head: &[u8],
        timed_tail: &[u8],
    ) -> Result<Vec<u8>, Self::Error> {
        let _ = (timed_head, timed_tail);
        self.exchange_frame(frame)
    }

    /// Sends `frame` as `exchange_frame_timed` does, for a call whose receiver
    /// may hold the reply for `wait_ms`, the wait the call declares. A
    /// transport with a per-call time limit widens it by `wait_ms`; an absolute
    /// deadline stays the whole budget. The default sends as
    /// `exchange_frame_timed` does.
    fn exchange_frame_waiting(
        &self,
        frame: &[u8],
        timed_head: &[u8],
        timed_tail: &[u8],
        wait_ms: u64,
    ) -> Result<Vec<u8>, Self::Error> {
        let _ = wait_ms;
        self.exchange_frame_timed(frame, timed_head, timed_tail)
    }
}

impl<T: FrameTransport + ?Sized> FrameTransport for &T {
    type Error = T::Error;
    fn write_frame(&self, frame: &[u8]) -> Result<(), Self::Error> {
        T::write_frame(self, frame)
    }
    fn exchange_frame(&self, frame: &[u8]) -> Result<Vec<u8>, Self::Error> {
        T::exchange_frame(self, frame)
    }
    fn exchange_frame_timed(
        &self,
        frame: &[u8],
        timed_head: &[u8],
        timed_tail: &[u8],
    ) -> Result<Vec<u8>, Self::Error> {
        T::exchange_frame_timed(self, frame, timed_head, timed_tail)
    }
    fn exchange_frame_waiting(
        &self,
        frame: &[u8],
        timed_head: &[u8],
        timed_tail: &[u8],
        wait_ms: u64,
    ) -> Result<Vec<u8>, Self::Error> {
        T::exchange_frame_waiting(self, frame, timed_head, timed_tail, wait_ms)
    }
}
impl<T: FrameTransport + ?Sized> FrameTransport for std::sync::Arc<T> {
    type Error = T::Error;
    fn write_frame(&self, frame: &[u8]) -> Result<(), Self::Error> {
        self.as_ref().write_frame(frame)
    }
    fn exchange_frame(&self, frame: &[u8]) -> Result<Vec<u8>, Self::Error> {
        self.as_ref().exchange_frame(frame)
    }
    fn exchange_frame_timed(
        &self,
        frame: &[u8],
        timed_head: &[u8],
        timed_tail: &[u8],
    ) -> Result<Vec<u8>, Self::Error> {
        self.as_ref().exchange_frame_timed(frame, timed_head, timed_tail)
    }
    fn exchange_frame_waiting(
        &self,
        frame: &[u8],
        timed_head: &[u8],
        timed_tail: &[u8],
        wait_ms: u64,
    ) -> Result<Vec<u8>, Self::Error> {
        self.as_ref().exchange_frame_waiting(frame, timed_head, timed_tail, wait_ms)
    }
}

/// A composite operation shares one waiting budget across all of its frames.
/// Implementations preserve any explicit deadline, cancellation and binding.
/// Fresh default budgets start once here; scoped frames never renew them.
pub trait ScopedTransport: FrameTransport {
    type Scoped: FrameTransport<Error = Self::Error> + Clone;
    fn call_scope(&self) -> Result<Self::Scoped, Self::Error>;

    /// The transport a composite operation's cancel goes out on after the
    /// caller stopped waiting: the same endpoint and binding without the
    /// caller's deadline and cancellation. The default is a fresh call scope.
    fn unwaited(&self) -> Result<Self::Scoped, Self::Error> {
        self.call_scope()
    }
}

/// Fills bytes from the operating system's random source: /dev/urandom, or
/// RtlGenRandom on Windows. Generated idempotency keys take their nonce here
/// (RULINGS-2026-11-24-generated-only-2.md, 2).
pub fn random_bytes(bytes: &mut [u8]) -> std::io::Result<()> {
    #[cfg(windows)]
    {
        #[link(name = "advapi32")]
        extern "system" {
            #[link_name = "SystemFunction036"]
            fn rtl_gen_random(buffer: *mut u8, length: u32) -> u8;
        }
        let length = u32::try_from(bytes.len()).map_err(std::io::Error::other)?;
        if unsafe { rtl_gen_random(bytes.as_mut_ptr(), length) } == 0 {
            return Err(std::io::Error::other("system random source unavailable"));
        }
        Ok(())
    }
    #[cfg(not(windows))]
    {
        use std::io::Read;
        std::fs::File::open("/dev/urandom")?.read_exact(bytes)
    }
}
