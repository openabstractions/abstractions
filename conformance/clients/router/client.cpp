#include <abstraction/router/rec.h>
#include <abstraction/ipc/frame.hpp>
#include <abstraction/facade/resolution.hpp>
#include <oa_fixture/host.hpp>
#include <algorithm>
#include <cctype>
#include <cstdlib>
#include <iostream>
#include <stdexcept>
#include <string>
namespace r = abstraction::router;
void require(bool condition,const char*message){if(!condition)throw std::runtime_error(message);}
void caller(const r::Observation& observed){
 require(!observed.caller.user_description.empty(),"missing bound user");
 auto path=observed.caller.path_description;std::transform(path.begin(),path.end(),path.begin(),[](unsigned char c){return char(std::tolower(c));});
 require(path.find("router_consumer")!=std::string::npos,"caller is not the C++ process");
}
// The runner hands this consumer the router endpoint; the client reads none.
static std::string handed_endpoint(){const char* value=std::getenv("ABSTRACTION_ROUTER_ENDPOINT");return value?value:"";}
int main(int argc,char**argv){
 try{
 if(argc!=2)return 2;std::string mode=argv[1];auto direct=abstraction::ipc::FrameTransport(handed_endpoint(),10000,abstraction::ipc::kDefaultMaxFrame);r::RouterClient<abstraction::ipc::FrameTransport> client(direct);
 if(mode=="absent"){bool refused=false;try{client.models(false);}catch(const std::exception&){refused=true;}require(refused,"absent service succeeded");std::cout<<"PASS: absent service, no fallback\n";return 0;}
 // The proof installs no runtime, so installed-runtime selection has no
 // evidence. The harness names its fixture host; this user's principal and that
 // program are then required of the resolver and the bound router service.
 auto resolver=abstraction::facade::ResolutionClient{};
 if(const char* program=std::getenv("OA_ROUTER_PROOF_SERVER_PROGRAM");program&&*program)
  resolver=resolver.with_server_expectation(oa_fixture::host(program));
 auto generic=abstraction::facade::resolve_service<r::RouterService>(resolver);
 auto models=generic->models(false);caller(models.observation);auto hosts=generic->hosts(false);caller(hosts.observation);
 if(mode=="empty"){require(models.models.empty()&&hosts.hosts.empty()&&hosts.asked.empty()&&hosts.doubled.empty(),"empty arrays changed");std::cout<<"PASS: empty model and host arrays\n";return 0;}
 require(models.models.size()==2&&hosts.hosts.size()==3,"wrong inventory");
 bool resident=false;for(const auto&f:models.models)for(const auto&a:f.names)if(a.host=="lemonade"&&a.resident&&a.servable)resident=true;require(resident,"resident alias lost");
 bool down=false;for(const auto&h:hosts.hosts)if(h.host=="ollama")down=!h.up&&!h.why.empty()&&h.installed==0&&h.resident.empty();require(down,"host failure was hidden");
 auto refreshed=client.models(true);require(refreshed.models.size()==models.models.size(),"fresh inventory changed");
 // ROUTE-D8: Lemonade's loaded ctx_size bounds the shared family; LM Studio's maximum bounds its own.
 r::OfferRequest wanted;wanted.placement=r::Placement::Any;wanted.reserve=4096;
 auto offered=generic->offer(wanted);require(offered.outcome==r::OfferOutcome::Offered,"offer refused");caller(offered.observation);require(offered.offers.size()==2,"wrong offer count");
 bool effective=false,maximum=false;
 for(const auto&o:offered.offers){
  if(o.servers==std::vector<std::string>{"lemonade","lmstudio"})effective=o.names.front()=="Qwen3.6-35B-A3B-GGUF"&&o.context==32768&&o.context_source=="effective"&&o.input==28672;
  if(o.servers==std::vector<std::string>{"lmstudio"})maximum=o.names==std::vector<std::string>{"google/gemma-4-26b-it"}&&o.context==131072&&o.context_source=="maximum"&&o.input==126976;}
 require(effective&&maximum,"offered context changed");
 // ObserveOffer: an empty cursor answers at once with Offer's offers and a cursor; that cursor with no wait answers the same.
 auto observed=generic->observe_offer(wanted,"",0);require(observed.outcome==r::OfferOutcome::Offered&&!observed.cursor.empty()&&observed.offers.size()==2,"observe offer changed");caller(observed.observation);
 auto unchanged=client.observe_offer(wanted,observed.cursor,0);require(unchanged.outcome==r::OfferOutcome::Offered&&unchanged.cursor==observed.cursor,"unchanged observation moved its cursor");
 auto badwait=client.observe_offer(wanted,observed.cursor,30001);require(badwait.outcome==r::OfferOutcome::Invalid&&badwait.cursor.empty()&&badwait.offers.empty(),"wait bound not refused");
 r::PickRequest request;request.model="qwen/qwen3.6-35b-a3b";request.fresh=false;
 auto picked=generic->pick(request);caller(picked.observation);require(picked.decision.verdict=="resident"&&picked.decision.loads==0&&picked.decision.endpoint.empty()&&!picked.decision.authorised.has_value(),"unrestricted resident choice changed");
 request.allowed.emplace(); // Present [] is NONE, not absent/all.
 auto denied=client.pick(request);require(denied.decision.verdict=="unauthorised"&&denied.decision.endpoint.empty()&&denied.decision.authorised.has_value()&&denied.decision.authorised->hosts.empty()&&!denied.decision.withheld.empty(),"empty allowance broadened");
 request.allowed->hosts={"lmstudio"};auto cold=client.pick(request);require(cold.decision.verdict=="would-load"&&cold.decision.loads==1&&cold.decision.host=="lmstudio"&&cold.decision.endpoint.empty(),"permitted fallback changed");
 request.model="";auto empty=client.pick(request);require(empty.decision.asked.empty()&&empty.decision.verdict=="unparseable"&&empty.decision.endpoint.empty(),"empty model changed");
 auto before=client.hosts(false);require(before.asked.size()==4,"audit lost decisions");for(const auto&a:before.asked)require(a.caller==before.observation.caller.path_description&&a.user==before.observation.caller.user_description,"audit not bound to caller");
 abstraction::ipc::FrameTransport transport(handed_endpoint(),10000,1<<20);
 for(const auto&item:std::vector<std::pair<std::string,std::string>>{
 {R"({"version":1,"service":"abstraction.router/router@1","method":"Missing","arguments":{}})","unknown_method"},
 {R"({"version":1,"service":"abstraction.router/router@1","method":"Pick","arguments":{"request":{"model":"qwen2.5","fresh":"false"}}})","wrong_type"},
 {R"({"version":1,"service":"abstraction.router/router@1","method":"Pick","arguments":{"request":{"model":"qwen2.5","fresh":false,"caller":{"path":"spoof"}}}})","unknown_field"}}){
 auto response=transport.exchange_frame(item.first);bool refused=false;auto method=item.second=="unknown_method"?"Missing":"Pick";
 try{r::detail::service_response(response,"abstraction.router/router@1",method);}catch(const r::ServiceError&e){refused=e.code==item.second;}
 require(refused,"wrong typed refusal");}
 require(client.hosts(false).asked.size()==before.asked.size(),"malformed or spoofed request reached provider");
 std::cout<<"PASS: Models, Hosts, Pick, Offer, ObserveOffer, caller audit, host failure, empty allowance, typed refusals\n";
 }catch(const std::exception&e){std::cerr<<e.what()<<'\n';return 1;}
}
