#include <abstraction/model/api/rec.h>
#include <abstraction/ipc/frame.hpp>
#ifndef MODEL_DIRECT
#include <abstraction/facade/client.hpp>
#include <abstraction/job/recipes/job_recipes.h>
#endif
#include <iostream>
void require_at(bool value,int line) {if(!value) throw std::runtime_error("model assertion failed at line "+std::to_string(line));}
#define require(value) require_at((value),__LINE__)
template<class F> void refuses_at(F f,int line) {bool caught=false;try{f();}catch(...){caught=true;}require_at(caught,line);}
#define refuses(f) refuses_at((f),__LINE__)
struct ModelReplyTransport {
 std::string reply;
 std::string exchange_frame(std::string_view) {return reply;}
};
// Outcome/payload presence belongs to the generated service client. The raw
// record codec permits these records so a malformed peer can be exercised.
void refuses_invalid_reply(const abstraction::model::api::LookupResult& result) {
 namespace api=abstraction::model::api;
 ModelReplyTransport transport{"{\"version\":1,\"service\":\"abstraction.model/resolver@1\",\"method\":\"Resolve\",\"ok\":true,\"payload\":{\"value\":"+api::to_json(result)+"}}"};
 api::ModelResolverClient<ModelReplyTransport> client(transport);
 try {client.resolve(api::Ref{});}
 catch(const api::ServiceError& error) {require(error.code=="invalid_result");return;}
 throw std::runtime_error("generated model client exposed an invalid reply");
}
int main(int argc,char** argv) {
 try {
  if(argc!=2 || std::string(argv[1])=="--help") {std::cout<<"model_consumer ENDPOINT\n";return 0;}
  const auto deadline=abstraction::ipc::Clock::now()+std::chrono::seconds(12);
  namespace api=abstraction::model::api;
#ifdef MODEL_DIRECT
  auto call=[&](abstraction::ipc::Deadline until,abstraction::ipc::CancellationToken token,const api::Ref& ref){
   auto transport=abstraction::ipc::FrameTransport(argv[1],until,abstraction::ipc::kDefaultMaxFrame).with_cancellation(token);
   return api::ModelResolverClient<abstraction::ipc::FrameTransport>(transport).resolve(ref);};
#else
  abstraction::facade::Machine machine(argv[1]);
  auto call=[&](abstraction::ipc::Deadline until,abstraction::ipc::CancellationToken token,const api::Ref& ref){
   return machine.with_cancellation(token).resolve_model_resolver({},abstraction::facade::Scope::Local,until)->resolve(ref);};
#endif
  auto resolve=[&](const api::Ref& ref){return call(deadline,{},ref);};
  api::Ref ref;ref.registry="fixture";ref.repo="weights";
  auto result=resolve(ref);require(result.outcome=="resolved" && result.request.has_value());
  require(result.request->artifact.size==21);
  ref.repo="private";auto privateResult=resolve(ref);require(privateResult.outcome=="unsupported_mapping" && !privateResult.request);
  ref.repo="missing";require(resolve(ref).outcome=="unavailable");
  ref.repo="weights";
  abstraction::ipc::CancellationSource source;source.cancel();
  refuses([&]{call(deadline,source.token(),ref);});
  refuses([&]{call(abstraction::ipc::Clock::now(),{},ref);});
  auto bad=result;bad.outcome=abstraction::model::api::LookupOutcome::Forbidden;refuses_invalid_reply(bad);
  bad=result;bad.request.reset();refuses_invalid_reply(bad);

#ifndef MODEL_DIRECT
  namespace jr=abstraction::job::recipes;
  auto bound=machine.resolve_job_operations({},abstraction::facade::Scope::Local,deadline);
  auto& jobs=bound.transport();
  auto history=abstraction::job::acceptance::RecoverableAcceptanceClient<abstraction::ipc::FrameTransport>(jobs).get_history_window();
  jr::SubmitInput in;in.owner=history.logical_owner;in.submission.identity={"model-download",history.history_epoch};in.submission.kind="download";
  auto encoded=abstraction::download::request::encode(*result.request);in.submission.spec.assign(encoded.begin(),encoded.end());
  const auto accepted=jr::submit(jobs,in);
  std::string last;
  for(const auto& state:jr::follow(jobs,{in.submission.identity,accepted.owner}))last=wire_name(state.state);
  require(last=="complete");
  std::string output;jr::CopyResultInput copy;copy.identity=in.submission.identity;copy.owner=accepted.owner;copy.parallel=16;
  copy.destination=[&](const std::uint8_t* data,std::size_t n){output.append(reinterpret_cast<const char*>(data),n);};
  require(jr::copy_result(jobs,copy).written==21 && output=="portable model result");
#endif
  std::cout<<"model lookup refusal cancellation passed\n";return 0;
 }catch(const std::exception& e){std::cerr<<e.what()<<'\n';return 1;}
}
