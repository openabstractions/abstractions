#include <abstraction/facade/client.hpp>
#include <iostream>
#include <set>
#include <thread>
// One version-1 log record of msg, as an application's handler builds it; the
// fixture writes it through the resolved Logger and checks the result.
static abstraction::logging::Record record_of(std::int64_t level, std::string msg, std::map<std::string, std::string> attrs = {}) {
    abstraction::logging::Record record;
    record.schema = 1;
    record.time = "2026-11-24T12:00:00.000000Z";
    record.level = level;
    record.msg = std::move(msg);
    record.attrs = std::move(attrs);
    abstraction::logging::Attestation self;
    self.by = "self";
    self.uid = self.gid = self.pid = -1;
    record.identity.push_back(std::move(self));
    return record;
}
void check(bool b){if(!b)throw std::runtime_error("observation assertion failed");}
template<class F>void refuses(F f){bool refused=false;try{f();}catch(...){refused=true;}check(refused);}
int main(int argc,char**argv){try{
 if(argc==2&&std::string(argv[1])=="--help"){std::cout<<"consumer runtime observe|unsupported|gap [cursor]\n";return 0;}
 if(argc<3)return 2;namespace af=abstraction::facade;namespace ipc=abstraction::ipc;namespace log=abstraction::logging;
 af::ResolutionClient resolver(argv[1]);const std::string mode=argv[2];
 if(mode=="unsupported"){bool refused=false;try{af::resolve_logging_observer(resolver);}catch(const af::ResolutionError&e){refused=e.status!="resolved";}check(refused);return 0;}
 auto observer=af::resolve_logging_observer(resolver);
 if(mode=="gap"){if(argc!=4)return 2;auto page=observer->observe(argv[3],3,65536,0);check(page.outcome=="gap"&&page.records.empty()&&page.next==argv[3]&&!page.at_end);return 0;}
 auto history=af::resolve_logging_reader(resolver);auto logger=af::resolve_logging_sink(resolver);auto page=history->read("",3,65536);check(page.outcome=="page"&&page.records.empty()&&page.at_end);auto cursor=page.next;
 auto start=ipc::Clock::now();std::exception_ptr writer_error;std::thread writer([&]{try{std::this_thread::sleep_for(std::chrono::milliseconds(80));logger->write(record_of(1,"arrived"));}catch(...){writer_error=std::current_exception();}});
 try{page=observer->observe(cursor,3,65536,1000);}catch(...){writer.join();throw;}writer.join();if(writer_error)std::rethrow_exception(writer_error);
 check(page.outcome=="page"&&page.records.size()==1&&page.records[0].msg=="arrived");check(ipc::Clock::now()-start>=std::chrono::milliseconds(50));cursor=page.next;
 for(int i=0;i<20;++i)logger->write(record_of(1,"slow-"+std::to_string(i)));
 std::set<std::string> seen;for(int calls=0;seen.size()<20&&calls<30;++calls){std::this_thread::sleep_for(std::chrono::milliseconds(10));page=observer->observe(cursor,3,65536,1000);check(page.outcome=="page"&&page.records.size()<=3);for(const auto&r:page.records)check(seen.insert(r.msg).second);cursor=page.next;}
 check(seen.size()==20);for(int i=0;i<20;++i)check(seen.count("slow-"+std::to_string(i))==1);
 ipc::CancellationSource source;auto canceled=af::resolve_logging_observer(resolver.with_cancellation(source.token()));std::thread cancel([&]{std::this_thread::sleep_for(std::chrono::milliseconds(50));source.cancel();});bool stopped=false;start=ipc::Clock::now();try{canceled->observe(cursor,3,65536,30000);}catch(const ipc::FrameError&e){stopped=e.status==ipc::Status::Cancelled;}cancel.join();check(stopped&&ipc::Clock::now()-start<std::chrono::seconds(1));
 check(history->read(cursor,3,65536).records.empty());logger->write(record_of(1,"after-cancel"));page=observer->observe(cursor,3,65536,1000);check(page.outcome=="page"&&page.records.size()==1&&page.records[0].msg=="after-cancel");cursor=page.next;
 auto shortwait=af::resolve_logging_observer(resolver,{},abstraction::facade::Scope::Local,ipc::Clock::now()+std::chrono::milliseconds(70));bool timed=false;try{shortwait->observe(cursor,3,65536,30000);}catch(const ipc::FrameError&e){timed=e.status==ipc::Status::Timeout;}check(timed);
 std::cout<<cursor<<'\n';return 0;
}catch(const std::exception&e){std::cerr<<e.what()<<'\n';return 1;}}
